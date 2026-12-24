// 同步收尾独立 ctx 与全量错误透出测试（internal/gitfetch/syncer.go）。
package gitfetch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"scanfix/internal/store"
)

func TestFinishWithExpiredContextStillPersistsResult(t *testing.T) {
	s := newSyncTaskSyncer(t)
	ctx := context.Background()
	n := "lib-finish"
	priv := "https://gitcode.test/example-scan/lib-finish.git"
	up := "https://gitcode.test/EXAMPLE-RN/lib-finish.git"
	lib, err := s.st.CreateLibrary(ctx, store.LibraryInput{Name: &n, PrivateRepoURL: &priv, UpstreamRepoURL: &up}, "test")
	if err != nil {
		t.Fatal(err)
	}
	br := "br1"
	b, err := s.st.CreateBatch(ctx, lib.ID, store.BatchInput{BranchName: &br}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.st.SetBatchSyncing(ctx, b.ID); err != nil {
		t.Fatal(err)
	}

	// 业务轮次 ctx 已超时取消（模拟 ParseBatch/拉 commit 超时后走到 finish）。
	deadCtx, cancel := context.WithTimeout(ctx, time.Nanosecond)
	time.Sleep(2 * time.Millisecond)
	defer cancel()

	s.finish(deadCtx, *b, "headsha", "basesha", 12345, errString("模拟解析超时"))

	got, err := s.st.GetBatch(ctx, b.ID)
	if err != nil || got == nil {
		t.Fatalf("读取批次失败: %v", err)
	}
	if got.SyncStatus != "failed" || got.HeadSHA != "headsha" {
		t.Fatalf("过期 ctx 收尾后批次状态未正确落库（可能仍卡 syncing）: status=%s head=%s", got.SyncStatus, got.HeadSHA)
	}
}

func TestRunOnceSurfacesLibraryErrors(t *testing.T) {
	t.Run("库拉取失败汇总返回非空", func(t *testing.T) {
		s := newSyncTaskSyncer(t)
		s.gm = NewManager(t.TempDir(), "", "", "")
		s.AfterSync = nil
		ctx := context.Background()
		n := "lib-bad"
		priv := "http://127.0.0.1:1/nonexistent-repo.git" // 本地端口 1 立即拒绝连接，测试快速失败
		up := "https://gitcode.test/EXAMPLE-RN/lib-bad.git"
		lib, err := s.st.CreateLibrary(ctx, store.LibraryInput{Name: &n, PrivateRepoURL: &priv, UpstreamRepoURL: &up}, "test")
		if err != nil {
			t.Fatal(err)
		}
		br := "br1"
		b, err := s.st.CreateBatch(ctx, lib.ID, store.BatchInput{BranchName: &br}, "test")
		if err != nil {
			t.Fatal(err)
		}

		err = s.RunOnce(ctx)
		if err == nil || !strings.Contains(err.Error(), "个库同步失败") {
			t.Fatalf("RunOnce 应汇总并返回库级错误而不是吞掉返回 nil，实际 err=%v", err)
		}
		got, gerr := s.st.GetBatch(ctx, b.ID)
		if gerr != nil || got.SyncStatus != "failed" {
			t.Fatalf("失败批次应标 failed 以便下轮全量重试: got=%+v err=%v", got, gerr)
		}
	})

	t.Run("存量库同步后自动发现新批次并当轮补同步", func(t *testing.T) {
		s := newSyncTaskSyncer(t)
		s.gm = NewManager(t.TempDir(), "", "", "")
		ctx := context.Background()

		// 预置存量库（mirror 不可达快速失败，验证发现钩子执行时存量库已经跑过同步）
		n0 := "existing-lib"
		p0 := "http://127.0.0.1:1/existing-lib.git"
		u0 := "https://gitcode.test/EXAMPLE-RN/existing-lib.git"
		lib0, err := s.st.CreateLibrary(ctx, store.LibraryInput{Name: &n0, PrivateRepoURL: &p0, UpstreamRepoURL: &u0}, "test")
		if err != nil {
			t.Fatal(err)
		}
		br0 := "br-old"
		b0, err := s.st.CreateBatch(ctx, lib0.ID, store.BatchInput{BranchName: &br0}, "test")
		if err != nil {
			t.Fatal(err)
		}

		var order []string
		var newLibID string
		s.DiscoverBatches = func(c context.Context) ([]string, error) {
			order = append(order, "discover")
			got0, gerr := s.st.GetBatch(c, b0.ID)
			if gerr != nil || got0 == nil || got0.SyncStatus == "pending" {
				t.Errorf("自动发现执行时存量库应已完成本轮同步尝试，实际 %+v err=%v", got0, gerr)
			}
			// 模拟自动发现在存量库 mirror 更新后发现了新批次（归属一个库）
			n1 := "discovered-lib"
			p1 := "http://127.0.0.1:1/discovered-lib.git"
			u1 := "https://gitcode.test/EXAMPLE-RN/discovered-lib.git"
			lib1, lerr := s.st.CreateLibrary(c, store.LibraryInput{Name: &n1, PrivateRepoURL: &p1, UpstreamRepoURL: &u1}, "auto")
			if lerr != nil {
				t.Errorf("发现闭包建库失败: %v", lerr)
				return nil, lerr
			}
			newLibID = lib1.ID
			br1 := "vodscan-1224"
			b1, berr := s.st.CreateBatch(c, lib1.ID, store.BatchInput{BranchName: &br1}, "auto")
			if berr != nil {
				t.Errorf("发现闭包建批次失败: %v", berr)
				return nil, berr
			}
			_ = b1
			// 同库预置一个老 ok 批次：验证补同步失败也不会连坐把它改标 failed。
			brOld := "br-old-ok"
			bOld, oerr := s.st.CreateBatch(c, lib1.ID, store.BatchInput{BranchName: &brOld}, "auto")
			if oerr != nil {
				t.Errorf("建老批次失败: %v", oerr)
			} else if _, uerr := s.st.DB.ExecContext(c, `UPDATE scan_batches SET sync_status='ok', head_sha='oldsha' WHERE id=?`, bOld.ID); uerr != nil {
				t.Errorf("预置老 ok 状态失败: %v", uerr)
			}
			// 返回重复与空串 ID，验证去重过滤。
			return []string{"", newLibID, newLibID}, nil
		}
		s.AfterSync = func(c context.Context) {
			order = append(order, "afterSync")
			// 在 AfterSync 执行时刻就断言新批次已补同步过（钉住「补同步在 AfterSync 前」顺序契约）。
			bs, gerr := s.st.ListBatches(c, newLibID)
			if gerr != nil || len(bs) != 2 {
				t.Errorf("AfterSync 时读取新库批次异常: n=%d err=%v", len(bs), gerr)
				return
			}
			for _, b := range bs {
				if b.SyncStatus == "pending" {
					t.Errorf("AfterSync 执行时新批次 %s 仍为 pending，说明补同步未在其之前完成", b.BranchName)
				}
				if b.BranchName == "br-old-ok" && b.SyncStatus != "ok" {
					t.Errorf("老 ok 批次不应被新批次补同步失败连坐，实际 %s", b.SyncStatus)
				}
			}
		}

		err = s.RunOnce(ctx)
		if err == nil || !strings.Contains(err.Error(), "个库同步失败") {
			t.Fatalf("存量库与补同步失败都应计入汇总错误，实际 err=%v", err)
		}
		if len(order) != 2 || order[0] != "discover" || order[1] != "afterSync" {
			t.Fatalf("钩子顺序应为 discover → afterSync，实际 %v", order)
		}
	})

	t.Run("自动发现子超时或失败不挤掉AfterSync", func(t *testing.T) {
		oldB := discoverSyncBudget
		discoverSyncBudget = 50 * time.Millisecond
		defer func() { discoverSyncBudget = oldB }()

		s := newSyncTaskSyncer(t)
		s.gm = NewManager(t.TempDir(), "", "", "")
		s.DiscoverBatches = func(c context.Context) ([]string, error) {
			<-c.Done() // 模拟自动发现接口卡住直到子超时
			return nil, c.Err()
		}
		afterCalled := false
		var afterCtxErr error
		s.AfterSync = func(c context.Context) {
			afterCalled = true
			afterCtxErr = c.Err()
		}

		start := time.Now()
		err := s.RunOnce(context.Background())
		if time.Since(start) > 5*time.Second {
			t.Fatalf("自动发现卡死应在子超时内退出，实际耗时 %v", time.Since(start))
		}
		if !afterCalled || afterCtxErr != nil {
			t.Fatalf("自动发现子超时后 AfterSync 仍应用父 ctx 正常执行: called=%v ctxErr=%v", afterCalled, afterCtxErr)
		}
		if err != nil {
			t.Fatalf("自动发现子超时本身不应让 RunOnce 报错（无其他库失败时应为 nil），实际 %v", err)
		}

		// 子分支：自动发现返回「部分新批次库 + 错误」时，这些已登记新批次仍当轮补同步，AfterSync 仍执行。
		s2 := newSyncTaskSyncer(t)
		s2.gm = NewManager(t.TempDir(), "", "", "")
		n := "part-lib"
		priv := "http://127.0.0.1:1/part-lib.git"
		up := "https://gitcode.test/EXAMPLE-RN/part-lib.git"
		pl, lerr := s2.st.CreateLibrary(context.Background(), store.LibraryInput{Name: &n, PrivateRepoURL: &priv, UpstreamRepoURL: &up}, "test")
		if lerr != nil {
			t.Fatal(lerr)
		}
		br := "br-part"
		if _, berr := s2.st.CreateBatch(context.Background(), pl.ID, store.BatchInput{BranchName: &br}, "test"); berr != nil {
			t.Fatal(berr)
		}
		s2.DiscoverBatches = func(context.Context) ([]string, error) {
			return []string{pl.ID}, errors.New("模拟自动发现中途接口报错")
		}
		after2 := false
		s2.AfterSync = func(context.Context) { after2 = true }
		_ = s2.RunOnce(context.Background())
		bs2, _ := s2.st.ListBatches(context.Background(), pl.ID)
		if !after2 || len(bs2) != 1 || bs2[0].SyncStatus == "pending" {
			t.Fatalf("部分发现结果也应触发补同步且执行 AfterSync: after=%v batches=%+v", after2, bs2)
		}
	})
}
