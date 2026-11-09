// 验收反馈与复核：主题/消息、状态机、验收人解析、关联与级联测试。
package store_test

import (
	"context"
	"testing"
	"time"

	"scanfix/internal/store"
)

func TestFeedbackLifecycle(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	libID := mustLib(t, s, "feedback-lib")
	if _, err := s.DB.ExecContext(ctx, `UPDATE libraries SET test_owner='tester1' WHERE id=?`, libID); err != nil {
		t.Fatal(err)
	}
	issue, err := s.CreateAcceptanceIssue(ctx, libID, store.AccIssueInput{Description: "验收发现问题"}, "tester1")
	if err != nil {
		t.Fatal(err)
	}
	otherLib := mustLib(t, s, "feedback-other")
	otherIssue, err := s.CreateAcceptanceIssue(ctx, otherLib, store.AccIssueInput{Description: "别库问题"}, "tester1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateFeedbackThread(ctx, libID, issue.ID, "  ", "vadev", "dev"); err == nil {
		t.Fatal("空反馈应拒绝")
	}
	if _, err := s.CreateFeedbackThread(ctx, libID, otherIssue.ID, "跨库", "vadev", "dev"); err == nil {
		t.Fatal("关联别库验收问题应拒绝")
	}

	th, err := s.CreateFeedbackThread(ctx, libID, issue.ID, "这条结论有疑问", "vadev", "dev")
	if err != nil || th.Status != store.FeedbackPendingReview || th.Assignee != "" || len(th.Messages) != 1 {
		t.Fatalf("创建反馈失败: %+v %v", th, err)
	}
	// 平台普通回复不改变待复核状态。
	th, err = s.ReplyFeedback(ctx, th.ID, "我们先核对一下", "tester1", "test", true, false)
	if err != nil || th.Status != store.FeedbackPendingReview {
		t.Fatalf("普通回复不应改状态: %+v %v", th, err)
	}
	th, err = s.ReplyFeedback(ctx, th.ID, "请补充真机截图", "tester1", "test", true, true)
	if err != nil || th.Status != store.FeedbackPendingVendor {
		t.Fatalf("要求补充状态错误: %+v %v", th, err)
	}
	th, err = s.ReplyFeedback(ctx, th.ID, "已补充", "vadev", "dev", false, false)
	if err != nil || th.Status != store.FeedbackPendingReview {
		t.Fatalf("供应商继续反馈应回到待复核: %+v %v", th, err)
	}
	th, err = s.ReviewFeedback(ctx, th.ID, "已复核，维持原结论", "tester1", "test")
	if err != nil || th.Status != store.FeedbackReviewed || th.ReviewedBy != "tester1" || th.ReviewedAt == 0 {
		t.Fatalf("完成复核失败: %+v %v", th, err)
	}
	th, err = s.ReplyFeedback(ctx, th.ID, "还有补充证据", "vadev", "dev", false, false)
	if err != nil || th.Status != store.FeedbackPendingReview || th.ReviewedBy != "" || th.ReviewedAt != 0 {
		t.Fatalf("再次反馈应重开并清复核结论: %+v %v", th, err)
	}
	if len(th.Messages) != 6 {
		t.Fatalf("应保留 6 条多轮消息: %d", len(th.Messages))
	}
	libThread, err := s.CreateFeedbackThread(ctx, libID, "", "库级综合反馈", "vadev", "dev")
	if err != nil {
		t.Fatal(err)
	}
	all, err := s.ListLibraryFeedback(ctx, libID, "")
	if err != nil || len(all) != 1 || all[0].ID != libThread.ID || all[0].AcceptanceIssueID != "" {
		t.Fatalf("库级列表应只含未关联问题的综合反馈: %+v %v", all, err)
	}
	linked, err := s.ListLibraryFeedback(ctx, libID, issue.ID)
	if err != nil || len(linked) != 1 || linked[0].ID != th.ID || len(linked[0].Messages) != 6 {
		t.Fatalf("问题列表应只含该验收问题反馈: %+v %v", linked, err)
	}
	if none, _ := s.ListLibraryFeedback(ctx, otherLib, ""); len(none) != 0 {
		t.Fatalf("别库不应看到反馈: %+v", none)
	}
}

func TestFeedbackDeleteRelations(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	libID := mustLib(t, s, "feedback-delete-lib")
	issue, err := s.CreateAcceptanceIssue(ctx, libID, store.AccIssueInput{Description: "待删除问题"}, "t1")
	if err != nil {
		t.Fatal(err)
	}
	th, err := s.CreateFeedbackThread(ctx, libID, issue.ID, "保留历史反馈", "v1", "dev")
	if err != nil {
		t.Fatal(err)
	}
	ok, err := s.DeleteAcceptanceIssue(ctx, issue.ID)
	if err != nil || !ok {
		t.Fatalf("删除验收问题失败: %v %v", ok, err)
	}
	got, err := s.GetFeedbackThread(ctx, th.ID)
	if err != nil || got.AcceptanceIssueID != "" || len(got.Messages) != 1 {
		t.Fatalf("删问题后应保留反馈但清空引用: %+v %v", got, err)
	}
	if ok, err := s.DeleteLibrary(ctx, libID); err != nil || !ok {
		t.Fatalf("删库失败: %v %v", ok, err)
	}
	if n := countAlive(t, s, "feedback_threads"); n != 0 {
		t.Fatalf("删库后反馈主题应软删: %d", n)
	}
	if n := countAlive(t, s, "feedback_messages"); n != 0 {
		t.Fatalf("删库后反馈消息应软删: %d", n)
	}
}

func TestFeedbackNumberAndLatestOrder(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	libID := mustLib(t, s, "feedback-number-lib")
	first, _ := s.CreateFeedbackThread(ctx, libID, "", "第一条", "v1", "dev")
	second, _ := s.CreateFeedbackThread(ctx, libID, "", "第二条", "v1", "dev")
	third, _ := s.CreateFeedbackThread(ctx, libID, "", "第三条", "v1", "dev")
	if first.FeedbackNo != 1 || second.FeedbackNo != 2 || third.FeedbackNo != 3 {
		t.Fatalf("库内序号应按创建顺序递增: %d %d %d", first.FeedbackNo, second.FeedbackNo, third.FeedbackNo)
	}
	if _, err := s.ReplyFeedback(ctx, first.ID, "第一条有新回复", "tester", "test", true, false); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Unix()
	if _, err := s.DB.ExecContext(ctx, `UPDATE feedback_threads SET updated_at=? WHERE id=?`, base+30, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE feedback_threads SET updated_at=? WHERE id=?`, base+10, second.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE feedback_threads SET updated_at=? WHERE id=?`, base+20, third.ID); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListLibraryFeedback(ctx, libID, "")
	if err != nil || len(rows) != 3 {
		t.Fatalf("列表错误: %+v %v", rows, err)
	}
	if rows[0].ID != first.ID || rows[1].ID != third.ID || rows[2].ID != second.ID {
		t.Fatalf("应按最新更新时间降序: %+v", rows)
	}
	if rows[0].FeedbackNo != 1 || rows[1].FeedbackNo != 3 || rows[2].FeedbackNo != 2 {
		t.Fatalf("排序后序号应保持创建序号: %+v", rows)
	}
}

func TestFeedbackTodoLifecycle(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	libID := mustLib(t, s, "feedback-todo-lib")
	vendor, err := s.CreateVendor(ctx, "反馈供应商", "seed")
	if err != nil {
		t.Fatal(err)
	}
	mustTodoUser(t, s, "tester", "ours", "test", "")
	mustTodoUser(t, s, "vadev", "vendor", "dev", vendor.ID)
	mustTodoUser(t, s, "vtest", "vendor", "test", vendor.ID)
	mustTodoUser(t, s, "vadmin", "vendor", "vendor_admin", vendor.ID)
	if _, err := s.DB.ExecContext(ctx, `UPDATE libraries SET test_owner='vtest',vendor_id=? WHERE id=?`, vendor.ID, libID); err != nil {
		t.Fatal(err)
	}
	// 指派平台 tester；供应商 test_owner 仅作干扰项，不得成为复核人。
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO library_acceptances(id,library_id,assignee) VALUES('acc-fb',?,'tester')`, libID); err != nil {
		t.Fatal(err)
	}
	th, err := s.CreateFeedbackThread(ctx, libID, "", "请复核验收结论", "vadev", "dev")
	if err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "tester", "F1") != 1 || todoCountOf(t, s, "vadev", "F2") != 0 {
		t.Fatal("新反馈应只产生验收人的 F1")
	}
	if _, err := s.ReplyFeedback(ctx, th.ID, "请补充证据", "tester", "test", true, true); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "tester", "F1") != 0 || todoCountOf(t, s, "vadev", "F2") != 1 {
		t.Fatal("要求补充后应转移为供应商 F2")
	}
	if _, err := s.ReplyFeedback(ctx, th.ID, "已补充", "vadev", "dev", false, false); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "tester", "F1") != 1 || todoCountOf(t, s, "vadev", "F2") != 0 {
		t.Fatal("供应商回复后应回到验收人 F1")
	}
	if _, err := s.ReviewFeedback(ctx, th.ID, "复核完成", "tester", "test"); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "tester", "F1") != 0 || todoCountOf(t, s, "vadev", "F2") != 0 {
		t.Fatal("完成复核后反馈待办应全部消除")
	}
}

func TestFeedbackReviewerFallsBackToAdminNotSupplier(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	libID := mustLib(t, s, "feedback-admin-fallback")
	vendor, err := s.CreateVendor(ctx, "反馈供应商", "seed")
	if err != nil {
		t.Fatal(err)
	}
	mustTodoUser(t, s, "admin", "ours", "admin", "")
	mustTodoUser(t, s, "vadev", "vendor", "dev", vendor.ID)
	mustTodoUser(t, s, "vtest", "vendor", "test", vendor.ID)
	if _, err := s.DB.ExecContext(ctx, `UPDATE libraries SET test_owner='vtest',vendor_id=? WHERE id=?`, vendor.ID, libID); err != nil {
		t.Fatal(err)
	}
	th, err := s.CreateFeedbackThread(ctx, libID, "", "请平台复核", "vadev", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if th.Assignee != "" {
		t.Fatalf("无平台验收人时应留空回退 admin，不能写供应商 test_owner: %q", th.Assignee)
	}
	compute(t, s)
	if todoCountOf(t, s, "admin", "F1") != 1 || todoCountOf(t, s, "vtest", "F1") != 0 || todoCountOf(t, s, "vadev", "F1") != 0 {
		t.Fatal("供应商提交反馈后只能通知 admin，不能通知供应商自审")
	}
}

func TestFeedbackNeedMoreFallsBackToRoleOwner(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	libID := mustLib(t, s, "feedback-role-owner")
	vendor, err := s.CreateVendor(ctx, "反馈供应商", "seed")
	if err != nil {
		t.Fatal(err)
	}
	mustTodoUser(t, s, "admin", "ours", "admin", "")
	mustTodoUser(t, s, "oldtest", "vendor", "test", vendor.ID)
	mustTodoUser(t, s, "vtest", "vendor", "test", vendor.ID)
	mustTodoUser(t, s, "vadmin", "vendor", "vendor_admin", vendor.ID)
	if _, err := s.DB.ExecContext(ctx, `UPDATE libraries SET test_owner='vtest',vendor_id=? WHERE id=?`, vendor.ID, libID); err != nil {
		t.Fatal(err)
	}
	th, err := s.CreateFeedbackThread(ctx, libID, "", "原反馈", "oldtest", "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplyFeedback(ctx, th.ID, "请补充", "admin", "admin", true, true); err != nil {
		t.Fatal(err)
	}
	// 最近作者失效时，按 author_role=test 回退到当前库测试责任人，而不是全体供应商管理员。
	if _, err := s.DB.ExecContext(ctx, `UPDATE users SET disabled_at=1 WHERE username='oldtest'`); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "vtest", "F2") != 1 || todoCountOf(t, s, "oldtest", "F2") != 0 || todoCountOf(t, s, "vadmin", "F2") != 0 {
		t.Fatal("最近反馈人失效后应通知当前库对应角色的测试责任人")
	}
	if _, err := s.ReplyFeedback(ctx, th.ID, "补充材料", "vtest", "test", false, false); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "vtest", "F2") != 0 || todoCountOf(t, s, "admin", "F1") != 1 {
		t.Fatal("供应商补充后应回到平台复核待办")
	}
}

func TestFeedbackReviewerFollowsCurrentAcceptanceAssignee(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	libID := mustLib(t, s, "feedback-reassign")
	vendor, err := s.CreateVendor(ctx, "反馈供应商", "seed")
	if err != nil {
		t.Fatal(err)
	}
	mustTodoUser(t, s, "admin", "ours", "admin", "")
	mustTodoUser(t, s, "testerA", "ours", "test", "")
	mustTodoUser(t, s, "testerB", "ours", "test", "")
	mustTodoUser(t, s, "vadev", "vendor", "dev", vendor.ID)
	if _, err := s.DB.ExecContext(ctx, `UPDATE libraries SET vendor_id=? WHERE id=?`, vendor.ID, libID); err != nil {
		t.Fatal(err)
	}
	th, err := s.CreateFeedbackThread(ctx, libID, "", "创建时未指派", "vadev", "dev")
	if err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "admin", "F1") != 1 {
		t.Fatal("未指派时先归 admin")
	}
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO library_acceptances(id,library_id,assignee) VALUES('acc-reassign',?,'testerA')`, libID); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "testerA", "F1") != 1 || todoCountOf(t, s, "admin", "F1") != 0 {
		t.Fatal("创建反馈后指派 testerA，历史反馈也应转给 testerA")
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE library_acceptances SET assignee='testerB' WHERE library_id=?`, libID); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "testerB", "F1") != 1 || todoCountOf(t, s, "testerA", "F1") != 0 {
		t.Fatal("改派 testerB 后旧验收人待办应消除，新验收人应收到通知")
	}
	if th.Assignee != "" {
		t.Fatal("创建时快照不应影响后续动态归属")
	}
}

func TestFeedbackNeedMoreFallsBackToVendorAdminWithoutOwners(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	libID := mustLib(t, s, "feedback-no-owner")
	vendor, err := s.CreateVendor(ctx, "反馈供应商", "seed")
	if err != nil {
		t.Fatal(err)
	}
	mustTodoUser(t, s, "admin", "ours", "admin", "")
	mustTodoUser(t, s, "olddev", "vendor", "dev", vendor.ID)
	mustTodoUser(t, s, "vadmin", "vendor", "vendor_admin", vendor.ID)
	if _, err := s.DB.ExecContext(ctx, `UPDATE libraries SET vendor_id=? WHERE id=?`, vendor.ID, libID); err != nil {
		t.Fatal(err)
	}
	th, err := s.CreateFeedbackThread(ctx, libID, "", "原反馈", "olddev", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplyFeedback(ctx, th.ID, "请补充", "admin", "admin", true, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE users SET disabled_at=1 WHERE username='olddev'`); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "vadmin", "F2") != 1 || todoCountOf(t, s, "olddev", "F2") != 0 {
		t.Fatal("最近作者和库责任人均不可用时，应回退本方供应商管理员")
	}
}
