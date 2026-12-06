package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestExtractACFromMarkdown(t *testing.T) {
	cases := []struct {
		name     string
		desc     string
		expected []ParsedACItem
	}{
		{
			name: "Chinese heading and explicit AC keys",
			desc: `## 背景
项目背景描述
## 验收标准（AC）
AC1 既有结构化 Issue 的 AC 可可靠提取并持久化为可独立操作的条目；新旧 Issue 均有合理兼容路径，原始目标不丢失。
AC2 TODO 可动态增删改状态、关联 AC、附证据及下一步；跨 Run、Agent、模型仍可获取一致当前状态。
AC3 TODO 完成不直接导致 AC 验收通过；AC 验收/驳回有证据和可追溯记录。
## 技术设计
详细技术方案`,
			expected: []ParsedACItem{
				{Key: "AC1", Title: "既有结构化 Issue 的 AC 可可靠提取并持久化为可独立操作的条目；新旧 Issue 均有合理兼容路径，原始目标不丢失。", Verified: false},
				{Key: "AC2", Title: "TODO 可动态增删改状态、关联 AC、附证据及下一步；跨 Run、Agent、模型仍可获取一致当前状态。", Verified: false},
				{Key: "AC3", Title: "TODO 完成不直接导致 AC 验收通过；AC 验收/驳回有证据和可追溯记录。", Verified: false},
			},
		},
		{
			name: "Bold AC key with bullets and colons",
			desc: `## 验收标准
- **AC1**：第一条验收条目
- **AC2**：第二条验收条目`,
			expected: []ParsedACItem{
				{Key: "AC1", Title: "第一条验收条目", Verified: false},
				{Key: "AC2", Title: "第二条验收条目", Verified: false},
			},
		},
		{
			name: "Checkboxes in AC section",
			desc: `## Acceptance Criteria
- [ ] AC1: Initial criteria pending
- [x] AC2: Already verified item
- [ ] Regular item without key`,
			expected: []ParsedACItem{
				{Key: "AC1", Title: "Initial criteria pending", Verified: false},
				{Key: "AC2", Title: "Already verified item", Verified: true},
				{Key: "AC3", Title: "Regular item without key", Verified: false},
			},
		},
		{
			name: "Numbered list in AC section",
			desc: `## AC
1. 第一项标准
2. 第二项标准`,
			expected: []ParsedACItem{
				{Key: "AC1", Title: "第一项标准", Verified: false},
				{Key: "AC2", Title: "第二项标准", Verified: false},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractACFromMarkdown(tc.desc)
			if len(got) != len(tc.expected) {
				t.Fatalf("expected %d items, got %d: %+v", len(tc.expected), len(got), got)
			}
			for i := range got {
				if got[i].Key != tc.expected[i].Key || got[i].Title != tc.expected[i].Title || got[i].Verified != tc.expected[i].Verified {
					t.Errorf("item %d mismatch: got %+v, want %+v", i, got[i], tc.expected[i])
				}
			}
		})
	}
}

func createLedgerTestIssue(t *testing.T, title, desc string) string {
	t.Helper()
	w := httptest.NewRecorder()
	req := newRequest("POST", "/api/issues?workspace_id="+testWorkspaceID, map[string]any{
		"title":       title,
		"description": desc,
		"status":      "todo",
		"priority":    "medium",
	})
	testHandler.CreateIssue(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("createLedgerTestIssue: %d %s", w.Code, w.Body.String())
	}
	var issue IssueResponse
	if err := json.NewDecoder(w.Body).Decode(&issue); err != nil {
		t.Fatalf("decode issue: %v", err)
	}
	return issue.ID
}

func TestIssueAC_ExtractAndLifecycle(t *testing.T) {
	desc := `## 背景说明
这是一个具有结构化 AC 的测试 Issue。

## 验收标准（AC）
AC1 既有结构化 Issue 的 AC 可可靠提取并持久化为可独立操作的条目。
AC2 TODO 可动态增删改状态、关联 AC。
AC3 TODO 完成不直接导致 AC 验收通过。

## 技术方案
方案细节...`

	issueID := createLedgerTestIssue(t, "AC Lifecycle Test", desc)

	// 1. Verify auto-initialization on CreateIssue: ACs already created
	wList := httptest.NewRecorder()
	reqList := newRequest("GET", "/api/issues/"+issueID+"/ac", nil)
	reqList = withURLParam(reqList, "id", issueID)
	testHandler.ListIssueACs(wList, reqList)
	if wList.Code != http.StatusOK {
		t.Fatalf("ListIssueACs: expected 200, got %d", wList.Code)
	}
	var listACs []IssueACResponse
	if err := json.NewDecoder(wList.Body).Decode(&listACs); err != nil {
		t.Fatalf("decode list ACs: %v", err)
	}
	if len(listACs) != 3 {
		t.Fatalf("expected 3 auto-initialized ACs, got %d", len(listACs))
	}
	if listACs[0].Key != "AC1" || listACs[0].Status != ACStatusUncompleted {
		t.Errorf("AC1 mismatch: got %+v", listACs[0])
	}

	// 2. Idempotency: re-extracting should not duplicate or overwrite
	w2 := httptest.NewRecorder()
	req2 := newRequest("POST", "/api/issues/"+issueID+"/ac/extract", nil)
	req2 = withURLParam(req2, "id", issueID)
	testHandler.ExtractIssueACs(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("ExtractIssueACs second time: expected 200, got %d", w2.Code)
	}
	var extractResp2 struct {
		ExtractedCount int               `json:"extracted_count"`
		ACs            []IssueACResponse `json:"acs"`
	}
	_ = json.NewDecoder(w2.Body).Decode(&extractResp2)
	if extractResp2.ExtractedCount != 0 {
		t.Errorf("second extract should extract 0 new items, got %d", extractResp2.ExtractedCount)
	}
	if len(extractResp2.ACs) != 3 {
		t.Errorf("total AC count should still be 3, got %d", len(extractResp2.ACs))
	}

	// 3. Extract with checkboxes [x] must still initialize as uncompleted without evidence
	issueWithoutAC := createLedgerTestIssue(t, "No AC Issue", "Plain description")
	wExCheck := httptest.NewRecorder()
	reqExCheck := newRequest("POST", "/api/issues/"+issueWithoutAC+"/ac/extract", map[string]any{
		"description": "## 验收标准\n- [x] AC1: Checked item\n- [ ] AC2: Unchecked item",
	})
	reqExCheck = withURLParam(reqExCheck, "id", issueWithoutAC)
	testHandler.ExtractIssueACs(wExCheck, reqExCheck)
	if wExCheck.Code != http.StatusOK {
		t.Fatalf("ExtractIssueACs with checkboxes: expected 200, got %d", wExCheck.Code)
	}
	var exCheckResp struct {
		ExtractedCount int               `json:"extracted_count"`
		ACs            []IssueACResponse `json:"acs"`
	}
	_ = json.NewDecoder(wExCheck.Body).Decode(&exCheckResp)
	if exCheckResp.ExtractedCount != 2 {
		t.Fatalf("expected 2 extracted items, got %d", exCheckResp.ExtractedCount)
	}
	for _, ac := range exCheckResp.ACs {
		if ac.Status != ACStatusUncompleted {
			t.Errorf("extracted AC %s should be uncompleted even if checked, got %s", ac.Key, ac.Status)
		}
	}

	// 4. Manual Create AC
	wCreate := httptest.NewRecorder()
	reqCreate := newRequest("POST", "/api/issues/"+issueID+"/ac", map[string]any{
		"key":   "AC4",
		"title": "第四项手工新增验收条目",
	})
	reqCreate = withURLParam(reqCreate, "id", issueID)
	testHandler.CreateIssueAC(wCreate, reqCreate)
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("CreateIssueAC: expected 201, got %d: %s", wCreate.Code, wCreate.Body.String())
	}
	var createdAC IssueACResponse
	_ = json.NewDecoder(wCreate.Body).Decode(&createdAC)
	if createdAC.Key != "AC4" || createdAC.Status != ACStatusUncompleted {
		t.Errorf("created AC mismatch: %+v", createdAC)
	}

	// Disallow creating directly in verified or rejected status
	wCreateBad := httptest.NewRecorder()
	reqCreateBad := newRequest("POST", "/api/issues/"+issueID+"/ac", map[string]any{
		"key":    "AC5",
		"title":  "Bypass verification",
		"status": "verified",
	})
	reqCreateBad = withURLParam(reqCreateBad, "id", issueID)
	testHandler.CreateIssueAC(wCreateBad, reqCreateBad)
	if wCreateBad.Code != http.StatusBadRequest {
		t.Fatalf("CreateIssueAC directly verified: expected 400, got %d", wCreateBad.Code)
	}

	// 5. UpdateIssueAC: disallow setting status to verified or rejected directly
	ac1ID := listACs[0].ID
	wUpdateBypass := httptest.NewRecorder()
	reqUpdateBypass := newRequest("PATCH", "/api/issues/"+issueID+"/ac/"+ac1ID, map[string]any{
		"status": "verified",
	})
	reqUpdateBypass = withURLParams(reqUpdateBypass, "id", issueID, "acId", ac1ID)
	testHandler.UpdateIssueAC(wUpdateBypass, reqUpdateBypass)
	if wUpdateBypass.Code != http.StatusBadRequest {
		t.Fatalf("UpdateIssueAC with status verified directly: expected 400, got %d", wUpdateBypass.Code)
	}

	// 6. Verify AC without evidence must fail with 400
	wVerifyEmpty := httptest.NewRecorder()
	reqVerifyEmpty := newRequest("POST", "/api/issues/"+issueID+"/ac/"+ac1ID+"/verify", map[string]any{
		"note": "empty evidence",
	})
	reqVerifyEmpty = withURLParams(reqVerifyEmpty, "id", issueID, "acId", ac1ID)
	testHandler.VerifyIssueAC(wVerifyEmpty, reqVerifyEmpty)
	if wVerifyEmpty.Code != http.StatusBadRequest {
		t.Fatalf("VerifyIssueAC without evidence: expected 400, got %d", wVerifyEmpty.Code)
	}

	// 7. Verify AC with evidence succeeds
	wVerify := httptest.NewRecorder()
	reqVerify := newRequest("POST", "/api/issues/"+issueID+"/ac/"+ac1ID+"/verify", map[string]any{
		"note": "QA passed automated tests",
		"evidence": []map[string]any{
			{"type": "test", "note": "All 42 test suites passed"},
			{"type": "run", "url": "run-12345"},
		},
	})
	reqVerify = withURLParams(reqVerify, "id", issueID, "acId", ac1ID)
	testHandler.VerifyIssueAC(wVerify, reqVerify)
	if wVerify.Code != http.StatusOK {
		t.Fatalf("VerifyIssueAC: expected 200, got %d: %s", wVerify.Code, wVerify.Body.String())
	}
	var verifiedAC IssueACResponse
	_ = json.NewDecoder(wVerify.Body).Decode(&verifiedAC)
	if verifiedAC.Status != ACStatusVerified {
		t.Errorf("expected status verified, got %s", verifiedAC.Status)
	}
	if verifiedAC.VerifiedAt == nil || *verifiedAC.VerifiedAt == "" {
		t.Errorf("expected verified_at to be populated")
	}
	if len(verifiedAC.Evidence) != 2 {
		t.Errorf("expected 2 evidence items, got %d", len(verifiedAC.Evidence))
	}

	// 8. Reject AC
	ac2ID := listACs[1].ID
	wReject := httptest.NewRecorder()
	reqReject := newRequest("POST", "/api/issues/"+issueID+"/ac/"+ac2ID+"/reject", map[string]any{
		"reason": "Boundary case fails on empty input",
	})
	reqReject = withURLParams(reqReject, "id", issueID, "acId", ac2ID)
	testHandler.RejectIssueAC(wReject, reqReject)
	if wReject.Code != http.StatusOK {
		t.Fatalf("RejectIssueAC: expected 200, got %d: %s", wReject.Code, wReject.Body.String())
	}
	var rejectedAC IssueACResponse
	_ = json.NewDecoder(wReject.Body).Decode(&rejectedAC)
	if rejectedAC.Status != ACStatusRejected {
		t.Errorf("expected status rejected, got %s", rejectedAC.Status)
	}
	if rejectedAC.RejectionReason != "Boundary case fails on empty input" {
		t.Errorf("unexpected rejection reason: %s", rejectedAC.RejectionReason)
	}

	// 9. Reopen AC resets to uncompleted
	wReopen := httptest.NewRecorder()
	reqReopen := newRequest("POST", "/api/issues/"+issueID+"/ac/"+ac2ID+"/reopen", map[string]any{
		"note": "Reopened for bug fix",
	})
	reqReopen = withURLParams(reqReopen, "id", issueID, "acId", ac2ID)
	testHandler.ReopenIssueAC(wReopen, reqReopen)
	if wReopen.Code != http.StatusOK {
		t.Fatalf("ReopenIssueAC: expected 200, got %d: %s", wReopen.Code, wReopen.Body.String())
	}
	var reopenedAC IssueACResponse
	_ = json.NewDecoder(wReopen.Body).Decode(&reopenedAC)
	if reopenedAC.Status != ACStatusUncompleted {
		t.Errorf("expected status uncompleted on reopen, got %s", reopenedAC.Status)
	}
	if reopenedAC.RejectionReason != "" {
		t.Errorf("expected cleared rejection reason, got %s", reopenedAC.RejectionReason)
	}

	// 10. Delete AC with audit
	wDel := httptest.NewRecorder()
	reqDel := newRequest("DELETE", "/api/issues/"+issueID+"/ac/"+createdAC.ID, nil)
	reqDel = withURLParams(reqDel, "id", issueID, "acId", createdAC.ID)
	testHandler.DeleteIssueAC(wDel, reqDel)
	if wDel.Code != http.StatusNoContent {
		t.Fatalf("DeleteIssueAC: expected 204, got %d: %s", wDel.Code, wDel.Body.String())
	}

	// Check audit trail contains deleted record
	wAud := httptest.NewRecorder()
	reqAud := newRequest("GET", "/api/issues/"+issueID+"/ledger", nil)
	reqAud = withURLParam(reqAud, "id", issueID)
	testHandler.GetIssueLedger(wAud, reqAud)
	var ledgerResp IssueLedgerResponse
	_ = json.NewDecoder(wAud.Body).Decode(&ledgerResp)
	hasDeleteAudit := false
	for _, a := range ledgerResp.Audit {
		if a.Action == "deleted" && a.TargetType == "ac" {
			hasDeleteAudit = true
			break
		}
	}
	if !hasDeleteAudit {
		t.Errorf("expected audit trail to contain deleted AC action")
	}
}

func TestIssueTodo_LifecycleAndACAssociation(t *testing.T) {
	issueID := createLedgerTestIssue(t, "TODO Lifecycle Test", "## 验收标准\n- **AC1**：支持动态 TODO\n- **AC2**：支持审计")

	// Extract ACs first
	wEx := httptest.NewRecorder()
	reqEx := newRequest("POST", "/api/issues/"+issueID+"/ac/extract", nil)
	reqEx = withURLParam(reqEx, "id", issueID)
	testHandler.ExtractIssueACs(wEx, reqEx)

	// 1. Create TODO associated with AC1
	wCreate := httptest.NewRecorder()
	reqCreate := newRequest("POST", "/api/issues/"+issueID+"/todos", map[string]any{
		"title":     "实现数据表迁移",
		"status":    TodoStatusPending,
		"next_step": "编写 up/down sql 文件",
		"ac_ids":    []string{"AC1"},
	})
	reqCreate = withURLParam(reqCreate, "id", issueID)
	testHandler.CreateIssueTodo(wCreate, reqCreate)
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("CreateIssueTodo: expected 201, got %d: %s", wCreate.Code, wCreate.Body.String())
	}
	var createdTodo IssueTodoResponse
	_ = json.NewDecoder(wCreate.Body).Decode(&createdTodo)
	if createdTodo.Status != TodoStatusPending || createdTodo.NextStep != "编写 up/down sql 文件" {
		t.Errorf("created todo mismatch: %+v", createdTodo)
	}
	if !reflect.DeepEqual(createdTodo.ACIDs, []string{"AC1"}) {
		t.Errorf("ac_ids mismatch: got %v", createdTodo.ACIDs)
	}

	// 2. Update TODO to in_progress with next_step
	wUpdate := httptest.NewRecorder()
	nextStep := "执行 make sqlc 生成代码"
	inProgress := TodoStatusInProgress
	reqUpdate := newRequest("PATCH", "/api/issues/"+issueID+"/todos/"+createdTodo.ID, map[string]any{
		"status":    inProgress,
		"next_step": nextStep,
	})
	reqUpdate = withURLParams(reqUpdate, "id", issueID, "todoId", createdTodo.ID)
	testHandler.UpdateIssueTodo(wUpdate, reqUpdate)
	if wUpdate.Code != http.StatusOK {
		t.Fatalf("UpdateIssueTodo: expected 200, got %d: %s", wUpdate.Code, wUpdate.Body.String())
	}

	// 3. Update TODO to blocked with blocked_reason
	wBlock := httptest.NewRecorder()
	blocked := TodoStatusBlocked
	blockedReason := "依赖的底层库正在升级"
	reqBlock := newRequest("PATCH", "/api/issues/"+issueID+"/todos/"+createdTodo.ID, map[string]any{
		"status":         blocked,
		"blocked_reason": blockedReason,
	})
	reqBlock = withURLParams(reqBlock, "id", issueID, "todoId", createdTodo.ID)
	testHandler.UpdateIssueTodo(wBlock, reqBlock)
	if wBlock.Code != http.StatusOK {
		t.Fatalf("UpdateIssueTodo (blocked): expected 200, got %d", wBlock.Code)
	}
	var blockedTodo IssueTodoResponse
	_ = json.NewDecoder(wBlock.Body).Decode(&blockedTodo)
	if blockedTodo.Status != TodoStatusBlocked || blockedTodo.BlockedReason != blockedReason {
		t.Errorf("blocked todo mismatch: %+v", blockedTodo)
	}

	// 4. Update TODO to completed
	wComplete := httptest.NewRecorder()
	completed := TodoStatusCompleted
	reqComplete := newRequest("PATCH", "/api/issues/"+issueID+"/todos/"+createdTodo.ID, map[string]any{
		"status": completed,
		"evidence": []map[string]any{
			{"type": "commit", "url": "sha-abcdef123"},
		},
	})
	reqComplete = withURLParams(reqComplete, "id", issueID, "todoId", createdTodo.ID)
	testHandler.UpdateIssueTodo(wComplete, reqComplete)
	if wComplete.Code != http.StatusOK {
		t.Fatalf("UpdateIssueTodo (completed): expected 200, got %d", wComplete.Code)
	}

	// 5. RULE AC3 INVARIANT CHECK: Completing a TODO must NOT mark AC1 as verified!
	wACList := httptest.NewRecorder()
	reqACList := newRequest("GET", "/api/issues/"+issueID+"/ac", nil)
	reqACList = withURLParam(reqACList, "id", issueID)
	testHandler.ListIssueACs(wACList, reqACList)
	var acs []IssueACResponse
	_ = json.NewDecoder(wACList.Body).Decode(&acs)
	for _, ac := range acs {
		if ac.Key == "AC1" && ac.Status == ACStatusVerified {
			t.Fatalf("VIOLATION OF AC3: Completing a TODO must NOT automatically mark AC1 as verified! got status: %s", ac.Status)
		}
	}

	// 6. Reopen TODO (e.g. QA rejection or follow-up fix required)
	wReopen := httptest.NewRecorder()
	reqReopen := newRequest("POST", "/api/issues/"+issueID+"/todos/"+createdTodo.ID+"/reopen", map[string]any{
		"next_step": "修复 QA 提出的边界问题",
		"note":      "QA 驳回后重开",
	})
	reqReopen = withURLParams(reqReopen, "id", issueID, "todoId", createdTodo.ID)
	testHandler.ReopenIssueTodo(wReopen, reqReopen)
	if wReopen.Code != http.StatusOK {
		t.Fatalf("ReopenIssueTodo: expected 200, got %d: %s", wReopen.Code, wReopen.Body.String())
	}
	var reopenedTodo IssueTodoResponse
	_ = json.NewDecoder(wReopen.Body).Decode(&reopenedTodo)
	if reopenedTodo.Status != TodoStatusInProgress {
		t.Errorf("expected reopened todo status to be in_progress, got %s", reopenedTodo.Status)
	}
	if reopenedTodo.BlockedReason != "" {
		t.Errorf("expected blocked_reason to be cleared on reopen, got %s", reopenedTodo.BlockedReason)
	}
	if reopenedTodo.NextStep != "修复 QA 提出的边界问题" {
		t.Errorf("next_step mismatch: %s", reopenedTodo.NextStep)
	}

	// 7. Verify creating TODO with invalid AC ID fails with 400
	wInvalidAC := httptest.NewRecorder()
	reqInvalidAC := newRequest("POST", "/api/issues/"+issueID+"/todos", map[string]any{
		"title":  "Invalid AC association",
		"ac_ids": []string{"INVALID_AC_KEY_999"},
	})
	reqInvalidAC = withURLParam(reqInvalidAC, "id", issueID)
	testHandler.CreateIssueTodo(wInvalidAC, reqInvalidAC)
	if wInvalidAC.Code != http.StatusBadRequest {
		t.Fatalf("CreateIssueTodo with invalid AC: expected 400, got %d", wInvalidAC.Code)
	}

	// 8. Delete TODO and verify deletion audit
	wDelTodo := httptest.NewRecorder()
	reqDelTodo := newRequest("DELETE", "/api/issues/"+issueID+"/todos/"+createdTodo.ID, nil)
	reqDelTodo = withURLParams(reqDelTodo, "id", issueID, "todoId", createdTodo.ID)
	testHandler.DeleteIssueTodo(wDelTodo, reqDelTodo)
	if wDelTodo.Code != http.StatusNoContent {
		t.Fatalf("DeleteIssueTodo: expected 204, got %d", wDelTodo.Code)
	}

	wAud2 := httptest.NewRecorder()
	reqAud2 := newRequest("GET", "/api/issues/"+issueID+"/ledger", nil)
	reqAud2 = withURLParam(reqAud2, "id", issueID)
	testHandler.GetIssueLedger(wAud2, reqAud2)
	var ledgerResp2 IssueLedgerResponse
	_ = json.NewDecoder(wAud2.Body).Decode(&ledgerResp2)
	hasDeleteTodoAudit := false
	for _, a := range ledgerResp2.Audit {
		if a.Action == "deleted" && a.TargetType == "todo" {
			hasDeleteTodoAudit = true
			break
		}
	}
	if !hasDeleteTodoAudit {
		t.Errorf("expected audit trail to contain deleted TODO action")
	}
}

func TestIssueTaskLedger_OptimisticConcurrency(t *testing.T) {
	issueID := createLedgerTestIssue(t, "Concurrency Test", "## 验收标准\n- **AC1**：并发保护")

	wGet := httptest.NewRecorder()
	reqGet := newRequest("GET", "/api/issues/"+issueID, nil)
	reqGet = withURLParam(reqGet, "id", issueID)
	testHandler.GetIssue(wGet, reqGet)
	var issueResp IssueResponse
	_ = json.NewDecoder(wGet.Body).Decode(&issueResp)

	// 1. ExpectedRevision mismatch returns 409
	wConflict := httptest.NewRecorder()
	badRev := issueResp.Revision + 100
	reqConflict := newRequest("POST", "/api/issues/"+issueID+"/ac", map[string]any{
		"title":             "Conflict AC",
		"expected_revision": badRev,
	})
	reqConflict = withURLParam(reqConflict, "id", issueID)
	testHandler.CreateIssueAC(wConflict, reqConflict)
	if wConflict.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict, got %d: %s", wConflict.Code, wConflict.Body.String())
	}

	// 2. ExpectedRevision matching succeeds and bumps revision
	wSuccess := httptest.NewRecorder()
	reqSuccess := newRequest("POST", "/api/issues/"+issueID+"/ac", map[string]any{
		"title":             "Guarded AC",
		"expected_revision": issueResp.Revision,
	})
	reqSuccess = withURLParam(reqSuccess, "id", issueID)
	testHandler.CreateIssueAC(wSuccess, reqSuccess)
	if wSuccess.Code != http.StatusCreated {
		t.Fatalf("expected 201 created, got %d: %s", wSuccess.Code, wSuccess.Body.String())
	}

	// 3. Issue revision should now be incremented
	wGet2 := httptest.NewRecorder()
	reqGet2 := newRequest("GET", "/api/issues/"+issueID, nil)
	reqGet2 = withURLParam(reqGet2, "id", issueID)
	testHandler.GetIssue(wGet2, reqGet2)
	var issueResp2 IssueResponse
	_ = json.NewDecoder(wGet2.Body).Decode(&issueResp2)
	if issueResp2.Revision <= issueResp.Revision {
		t.Fatalf("expected bumped revision > %d, got %d", issueResp.Revision, issueResp2.Revision)
	}
}

func TestIssueLedger_CompositeSummary(t *testing.T) {
	issueID := createLedgerTestIssue(t, "Composite Ledger Test", `## 验收标准
- **AC1**：第一项
- **AC2**：第二项`)

	// Extract ACs
	wEx := httptest.NewRecorder()
	reqEx := newRequest("POST", "/api/issues/"+issueID+"/ac/extract", nil)
	reqEx = withURLParam(reqEx, "id", issueID)
	testHandler.ExtractIssueACs(wEx, reqEx)

	// Create TODO 1 (in_progress)
	wT1 := httptest.NewRecorder()
	reqT1 := newRequest("POST", "/api/issues/"+issueID+"/todos", map[string]any{
		"title":     "任务一",
		"status":    TodoStatusInProgress,
		"next_step": "进行中的具体步骤",
		"ac_ids":    []string{"AC1"},
	})
	reqT1 = withURLParam(reqT1, "id", issueID)
	testHandler.CreateIssueTodo(wT1, reqT1)

	// Create TODO 2 (blocked)
	wT2 := httptest.NewRecorder()
	reqT2 := newRequest("POST", "/api/issues/"+issueID+"/todos", map[string]any{
		"title":          "任务二",
		"status":         TodoStatusBlocked,
		"blocked_reason": "缺少测试数据",
		"ac_ids":         []string{"AC2"},
	})
	reqT2 = withURLParam(reqT2, "id", issueID)
	testHandler.CreateIssueTodo(wT2, reqT2)

	// Fetch Composite Ledger
	wLedger := httptest.NewRecorder()
	reqLedger := newRequest("GET", "/api/issues/"+issueID+"/ledger", nil)
	reqLedger = withURLParam(reqLedger, "id", issueID)
	testHandler.GetIssueLedger(wLedger, reqLedger)
	if wLedger.Code != http.StatusOK {
		t.Fatalf("GetIssueLedger: expected 200, got %d: %s", wLedger.Code, wLedger.Body.String())
	}

	var ledger IssueLedgerResponse
	if err := json.NewDecoder(wLedger.Body).Decode(&ledger); err != nil {
		t.Fatalf("decode ledger: %v", err)
	}

	if ledger.Summary.ACTotal != 2 {
		t.Errorf("expected 2 ACs, got %d", ledger.Summary.ACTotal)
	}
	if ledger.Summary.TodoTotal != 2 {
		t.Errorf("expected 2 TODOs, got %d", ledger.Summary.TodoTotal)
	}
	if ledger.Summary.TodoInProgress != 1 || ledger.Summary.TodoBlocked != 1 {
		t.Errorf("todo summary status mismatch: %+v", ledger.Summary)
	}
	if len(ledger.Summary.CurrentNextSteps) < 2 {
		t.Errorf("expected at least 2 next steps, got %d: %v", len(ledger.Summary.CurrentNextSteps), ledger.Summary.CurrentNextSteps)
	}
	if len(ledger.Audit) < 4 { // 2 AC extracted audits + 2 TODO created audits
		t.Errorf("expected at least 4 audit events, got %d", len(ledger.Audit))
	}

	// Verify cross reference: AC1 should have linked_todo_ids containing TODO 1
	var ac1 IssueACResponse
	for _, ac := range ledger.ACs {
		if ac.Key == "AC1" {
			ac1 = ac
			break
		}
	}
	if len(ac1.LinkedTodoIDs) != 1 {
		t.Errorf("expected AC1 to link to 1 TODO, got %d: %v", len(ac1.LinkedTodoIDs), ac1.LinkedTodoIDs)
	}
}

func TestIssueACOwnershipAndVerificationReset(t *testing.T) {
	issueID := createLedgerTestIssue(t, "AC ownership source", "## 验收标准\n- **AC1**：original acceptance target")
	otherIssueID := createLedgerTestIssue(t, "AC ownership other", "plain description")

	list := httptest.NewRecorder()
	listReq := newRequest("GET", "/api/issues/"+issueID+"/ac", nil)
	listReq = withURLParam(listReq, "id", issueID)
	testHandler.ListIssueACs(list, listReq)
	var acs []IssueACResponse
	if err := json.NewDecoder(list.Body).Decode(&acs); err != nil || len(acs) != 1 {
		t.Fatalf("list source ACs: err=%v count=%d", err, len(acs))
	}
	ac := acs[0]

	verify := httptest.NewRecorder()
	verifyReq := newRequest("POST", "/api/issues/"+issueID+"/ac/"+ac.ID+"/verify", map[string]any{
		"evidence": []map[string]any{{"type": "test", "note": "verified before reset"}},
	})
	verifyReq = withURLParams(verifyReq, "id", issueID, "acId", ac.ID)
	testHandler.VerifyIssueAC(verify, verifyReq)
	if verify.Code != http.StatusOK {
		t.Fatalf("verify source AC: %d %s", verify.Code, verify.Body.String())
	}

	ledgerBefore := httptest.NewRecorder()
	ledgerBeforeReq := newRequest("GET", "/api/issues/"+issueID+"/ledger", nil)
	ledgerBeforeReq = withURLParam(ledgerBeforeReq, "id", issueID)
	testHandler.GetIssueLedger(ledgerBefore, ledgerBeforeReq)
	var before IssueLedgerResponse
	if err := json.NewDecoder(ledgerBefore.Body).Decode(&before); err != nil {
		t.Fatalf("decode source ledger before cross-issue requests: %v", err)
	}

	otherLedgerBefore := httptest.NewRecorder()
	otherLedgerBeforeReq := newRequest("GET", "/api/issues/"+otherIssueID+"/ledger", nil)
	otherLedgerBeforeReq = withURLParam(otherLedgerBeforeReq, "id", otherIssueID)
	testHandler.GetIssueLedger(otherLedgerBefore, otherLedgerBeforeReq)
	var otherBefore IssueLedgerResponse
	if err := json.NewDecoder(otherLedgerBefore.Body).Decode(&otherBefore); err != nil {
		t.Fatalf("decode other ledger before cross-issue requests: %v", err)
	}

	for name, handler := range map[string]func(http.ResponseWriter, *http.Request){
		"verify": testHandler.VerifyIssueAC,
		"reject": testHandler.RejectIssueAC,
	} {
		w := httptest.NewRecorder()
		body := map[string]any{"reason": "must not be written"}
		if name == "verify" {
			body = map[string]any{"evidence": []map[string]any{{"type": "test", "note": "must not be written"}}}
		}
		req := newRequest("POST", "/api/issues/"+otherIssueID+"/ac/"+ac.ID+"/"+name, body)
		req = withURLParams(req, "id", otherIssueID, "acId", ac.ID)
		handler(w, req)
		if w.Code != http.StatusNotFound {
			t.Errorf("cross-issue %s status=%d want 404: %s", name, w.Code, w.Body.String())
		}
	}

	ledgerAfter := httptest.NewRecorder()
	ledgerAfterReq := newRequest("GET", "/api/issues/"+issueID+"/ledger", nil)
	ledgerAfterReq = withURLParam(ledgerAfterReq, "id", issueID)
	testHandler.GetIssueLedger(ledgerAfter, ledgerAfterReq)
	var after IssueLedgerResponse
	if err := json.NewDecoder(ledgerAfter.Body).Decode(&after); err != nil {
		t.Fatalf("decode source ledger after cross-issue requests: %v", err)
	}
	if len(after.Audit) != len(before.Audit) || after.ACs[0].Status != ACStatusVerified {
		t.Fatalf("cross-issue requests mutated source ledger: before=%d after=%d status=%s", len(before.Audit), len(after.Audit), after.ACs[0].Status)
	}

	otherLedgerAfter := httptest.NewRecorder()
	otherLedgerAfterReq := newRequest("GET", "/api/issues/"+otherIssueID+"/ledger", nil)
	otherLedgerAfterReq = withURLParam(otherLedgerAfterReq, "id", otherIssueID)
	testHandler.GetIssueLedger(otherLedgerAfter, otherLedgerAfterReq)
	var otherAfter IssueLedgerResponse
	if err := json.NewDecoder(otherLedgerAfter.Body).Decode(&otherAfter); err != nil {
		t.Fatalf("decode other ledger after cross-issue requests: %v", err)
	}
	if len(otherAfter.Audit) != len(otherBefore.Audit) {
		t.Fatalf("cross-issue requests wrote other issue audit: before=%d after=%d", len(otherBefore.Audit), len(otherAfter.Audit))
	}

	update := httptest.NewRecorder()
	updateReq := newRequest("PATCH", "/api/issues/"+issueID+"/ac/"+ac.ID, map[string]any{
		"title":  "changed acceptance target",
		"status": ACStatusPendingVerification,
	})
	updateReq = withURLParams(updateReq, "id", issueID, "acId", ac.ID)
	testHandler.UpdateIssueAC(update, updateReq)
	if update.Code != http.StatusOK {
		t.Fatalf("update changed title: %d %s", update.Code, update.Body.String())
	}
	var titleReset IssueACResponse
	_ = json.NewDecoder(update.Body).Decode(&titleReset)
	if titleReset.Status != ACStatusUncompleted || titleReset.VerifiedAt != nil || titleReset.VerifiedByID != nil || titleReset.VerifiedByType != nil || titleReset.RejectionReason != "" {
		t.Fatalf("title change did not clear verification state: %+v", titleReset)
	}

	verifyAgain := httptest.NewRecorder()
	verifyAgainReq := newRequest("POST", "/api/issues/"+issueID+"/ac/"+ac.ID+"/verify", map[string]any{
		"evidence": []map[string]any{{"type": "test", "note": "verified for evidence reset"}},
	})
	verifyAgainReq = withURLParams(verifyAgainReq, "id", issueID, "acId", ac.ID)
	testHandler.VerifyIssueAC(verifyAgain, verifyAgainReq)
	if verifyAgain.Code != http.StatusOK {
		t.Fatalf("reverify source AC: %d %s", verifyAgain.Code, verifyAgain.Body.String())
	}

	clearEvidence := httptest.NewRecorder()
	clearEvidenceReq := newRequest("PATCH", "/api/issues/"+issueID+"/ac/"+ac.ID, map[string]any{"evidence": []map[string]any{}})
	clearEvidenceReq = withURLParams(clearEvidenceReq, "id", issueID, "acId", ac.ID)
	testHandler.UpdateIssueAC(clearEvidence, clearEvidenceReq)
	if clearEvidence.Code != http.StatusOK {
		t.Fatalf("clear AC evidence: %d %s", clearEvidence.Code, clearEvidence.Body.String())
	}
	var evidenceReset IssueACResponse
	_ = json.NewDecoder(clearEvidence.Body).Decode(&evidenceReset)
	if evidenceReset.Status != ACStatusUncompleted || evidenceReset.VerifiedAt != nil || evidenceReset.VerifiedByID != nil || evidenceReset.VerifiedByType != nil {
		t.Fatalf("cleared evidence did not reset verification state: %+v", evidenceReset)
	}

	combinedReset := httptest.NewRecorder()
	combinedResetReq := newRequest("PATCH", "/api/issues/"+issueID+"/ac/"+ac.ID, map[string]any{
		"title":  "new target while uncompleted",
		"status": ACStatusPendingVerification,
	})
	combinedResetReq = withURLParams(combinedResetReq, "id", issueID, "acId", ac.ID)
	testHandler.UpdateIssueAC(combinedReset, combinedResetReq)
	var combinedResetResult IssueACResponse
	_ = json.NewDecoder(combinedReset.Body).Decode(&combinedResetResult)
	if combinedReset.Code != http.StatusOK || combinedResetResult.Status != ACStatusUncompleted || combinedResetResult.VerifiedAt != nil || combinedResetResult.RejectionReason != "" {
		t.Fatalf("title change plus pending status bypassed reset: status=%d result=%+v", combinedReset.Code, combinedResetResult)
	}

	blankTitle := httptest.NewRecorder()
	blankTitleReq := newRequest("PATCH", "/api/issues/"+issueID+"/ac/"+ac.ID, map[string]any{"title": "   "})
	blankTitleReq = withURLParams(blankTitleReq, "id", issueID, "acId", ac.ID)
	testHandler.UpdateIssueAC(blankTitle, blankTitleReq)
	if blankTitle.Code != http.StatusBadRequest {
		t.Fatalf("blank title status=%d want 400: %s", blankTitle.Code, blankTitle.Body.String())
	}

	ledgerReset := httptest.NewRecorder()
	ledgerResetReq := newRequest("GET", "/api/issues/"+issueID+"/ledger", nil)
	ledgerResetReq = withURLParam(ledgerResetReq, "id", issueID)
	testHandler.GetIssueLedger(ledgerReset, ledgerResetReq)
	var resetLedger IssueLedgerResponse
	_ = json.NewDecoder(ledgerReset.Body).Decode(&resetLedger)
	resetAudits := 0
	combinedResetAudit := false
	for _, entry := range resetLedger.Audit {
		if entry.Action == "status_changed" && entry.ToStatus == ACStatusUncompleted && entry.Note != "" {
			resetAudits++
		}
		if entry.Action == "updated" && entry.ToStatus == ACStatusUncompleted && entry.Note == "reset to uncompleted because acceptance criterion title changed" {
			combinedResetAudit = true
		}
	}
	if resetAudits < 2 || !combinedResetAudit {
		t.Fatalf("expected traceable title and evidence reset audits (including combined patch), got status_changes=%d combined=%t", resetAudits, combinedResetAudit)
	}

	verifyWhitespace := httptest.NewRecorder()
	verifyWhitespaceReq := newRequest("POST", "/api/issues/"+issueID+"/ac/"+ac.ID+"/verify", map[string]any{
		"evidence": []map[string]any{{"type": "test", "note": "verified before whitespace update"}},
	})
	verifyWhitespaceReq = withURLParams(verifyWhitespaceReq, "id", issueID, "acId", ac.ID)
	testHandler.VerifyIssueAC(verifyWhitespace, verifyWhitespaceReq)
	if verifyWhitespace.Code != http.StatusOK {
		t.Fatalf("verify before whitespace update: %d %s", verifyWhitespace.Code, verifyWhitespace.Body.String())
	}
	whitespace := httptest.NewRecorder()
	whitespaceReq := newRequest("PATCH", "/api/issues/"+issueID+"/ac/"+ac.ID, map[string]any{"title": "  new target while uncompleted  "})
	whitespaceReq = withURLParams(whitespaceReq, "id", issueID, "acId", ac.ID)
	testHandler.UpdateIssueAC(whitespace, whitespaceReq)
	var whitespaceResult IssueACResponse
	_ = json.NewDecoder(whitespace.Body).Decode(&whitespaceResult)
	if whitespace.Code != http.StatusOK || whitespaceResult.Status != ACStatusVerified || whitespaceResult.VerifiedAt == nil {
		t.Fatalf("whitespace-only title change unexpectedly reset AC: status=%d result=%+v", whitespace.Code, whitespaceResult)
	}
}

func TestIssueLedgerValidationDoesNotAdvanceRevision(t *testing.T) {
	issueID := createLedgerTestIssue(t, "ledger validation", "plain description")
	getRevision := func() int64 {
		w := httptest.NewRecorder()
		req := newRequest("GET", "/api/issues/"+issueID, nil)
		req = withURLParam(req, "id", issueID)
		testHandler.GetIssue(w, req)
		var issue IssueResponse
		_ = json.NewDecoder(w.Body).Decode(&issue)
		return issue.Revision
	}

	beforeExtract := getRevision()
	extract := httptest.NewRecorder()
	extractReq := newRequest("POST", "/api/issues/"+issueID+"/ac/extract", map[string]any{"expected_revision": beforeExtract})
	extractReq = withURLParam(extractReq, "id", issueID)
	testHandler.ExtractIssueACs(extract, extractReq)
	if extract.Code != http.StatusOK || getRevision() != beforeExtract {
		t.Fatalf("empty extraction changed revision: status=%d before=%d after=%d", extract.Code, beforeExtract, getRevision())
	}

	beforeTodo := getRevision()
	invalidTodo := httptest.NewRecorder()
	invalidTodoReq := newRequest("POST", "/api/issues/"+issueID+"/todos", map[string]any{
		"title":             "invalid assignee should not advance revision",
		"assignee_id":       "not-a-uuid",
		"expected_revision": beforeTodo,
	})
	invalidTodoReq = withURLParam(invalidTodoReq, "id", issueID)
	testHandler.CreateIssueTodo(invalidTodo, invalidTodoReq)
	if invalidTodo.Code != http.StatusBadRequest || getRevision() != beforeTodo {
		t.Fatalf("invalid todo changed revision: status=%d before=%d after=%d", invalidTodo.Code, beforeTodo, getRevision())
	}
}
