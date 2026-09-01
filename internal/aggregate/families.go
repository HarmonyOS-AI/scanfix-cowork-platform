// 问题族规则自动关联（设计 11 一期规则）：同库 + file+symbol 一致 + 标题相似 → 挂族。
// 在批次解析后对新解析的问题执行；挂/建族后由 AttachFinding 内部自动重算版本集合。
package aggregate

import (
	"context"
	"log/slog"
)

// AutoAssignFamilies 把一个批次内未挂族的问题按规则自动关联到问题族。
// 规则：同库 + file 与 symbol 均一致（两者都非空）+ 标题相似（TitleRatio）。
// 优先挂入既有族；命中无族的同类问题则建族并双方挂入。返回新挂族的问题数。
func (a *Aggregator) AutoAssignFamilies(ctx context.Context, libraryID, batchID string) (int, error) {
	newFindings, err := a.st.ListUnassignedFindings(ctx, batchID)
	if err != nil {
		return 0, err
	}
	assigned := 0
	for _, f := range newFindings {
		if f.File == "" || f.Symbol == "" {
			continue // 规则要求 file+symbol 一致，缺字段不参与
		}
		siblings, err := a.st.FindSiblingFindings(ctx, libraryID, f.File, f.Symbol, f.ID)
		if err != nil {
			return assigned, err
		}
		for _, sib := range siblings {
			if !TitleSimilar(f.Title, sib.Title, a.p.TitleRatio) {
				continue
			}
			famID := sib.FamilyID
			if famID == "" {
				// 命中无族同类：建族并先挂同类
				title := f.Title
				if len([]rune(title)) > 60 {
					title = string([]rune(title)[:60])
				}
				fam, err := a.st.CreateFamily(ctx, libraryID, title, "规则自动建族（file+symbol+标题相似）", "auto")
				if err != nil {
					return assigned, err
				}
				famID = fam.ID
				if err := a.st.AttachFinding(ctx, famID, sib.ID); err != nil {
					return assigned, err
				}
				slog.Info("规则自动建族", "library", libraryID, "family", famID, "title", title)
			}
			if err := a.st.AttachFinding(ctx, famID, f.ID); err != nil {
				return assigned, err
			}
			assigned++
			slog.Info("规则自动挂族", "finding", f.FindingKey, "family", famID)
			break // 一条问题只挂一个族
		}
	}
	return assigned, nil
}
