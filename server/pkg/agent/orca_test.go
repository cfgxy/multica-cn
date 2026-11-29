package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOrcaBuildLaunchArgs(t *testing.T) {
	opts := ExecOptions{
		Cwd:   "/workspace/project",
		Model: "pi",
	}
	args := buildOrcaLaunchArgs("test prompt", opts)

	expectedPrefix := []string{"agent", "launch", "--agent", "pi", "--prompt", "test prompt"}
	for i, p := range expectedPrefix {
		if args[i] != p {
			t.Errorf("args[%d] = %q, want %q", i, args[i], p)
		}
	}

	foundWorktree := false
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--worktree" && args[i+1] == "path:/workspace/project" {
			foundWorktree = true
			break
		}
	}
	if !foundWorktree {
		t.Errorf("expected --worktree path:/workspace/project in %v", args)
	}

	if args[len(args)-1] != "--json" {
		t.Errorf("expected --json at end, got %q", args[len(args)-1])
	}
}

func TestOrcaBuildLaunchArgsCustomModel(t *testing.T) {
	opts := ExecOptions{
		Model: "gpt-5.6-terra",
	}
	args := buildOrcaLaunchArgs("prompt", opts)

	foundModel := false
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--model" && args[i+1] == "gpt-5.6-terra" {
			foundModel = true
			break
		}
	}
	if !foundModel {
		t.Errorf("expected --model gpt-5.6-terra in %v", args)
	}
}

func TestOrcaGNOMEScreenReaderDetection(t *testing.T) {
	// Directly check /usr/bin/orca
	if !IsGnomeScreenReader("/usr/bin/orca") {
		t.Errorf("expected IsGnomeScreenReader(\"/usr/bin/orca\") = true")
	}

	// Create a temp file containing GNOME script content
	tmpDir := t.TempDir()
	fakeGnome := filepath.Join(tmpDir, "orca")
	if err := os.WriteFile(fakeGnome, []byte("#!/usr/bin/python3\nimport orca.orca\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if !IsGnomeScreenReader(fakeGnome) {
		t.Errorf("expected IsGnomeScreenReader on gnome python script = true")
	}

	// Create a non-GNOME CLI file
	fakeStably := filepath.Join(tmpDir, "stably-orca")
	if err := os.WriteFile(fakeStably, []byte("#!/bin/sh\nexec node orcad.js \"$@\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if IsGnomeScreenReader(fakeStably) {
		t.Errorf("expected IsGnomeScreenReader on stably script = false")
	}
}

func TestOrcaResolveExecutablePathRejectsGNOME(t *testing.T) {
	cfg := Config{
		ExecutablePath: "/usr/bin/orca",
	}
	_, err := resolveOrcaExecutablePath(cfg)
	if err == nil {
		t.Fatalf("expected error resolving /usr/bin/orca, got nil")
	}
	if !strings.Contains(err.Error(), "GNOME screen reader") {
		t.Errorf("expected error to mention GNOME screen reader, got: %v", err)
	}
}

func TestOrcaLaunchOutputParsing(t *testing.T) {
	rawJSON := `{
		"id": "123",
		"ok": true,
		"result": {
			"outcome": {
				"kind": "structured",
				"sessionId": "4e08f884-df71-4767-98a0-34c89948713d",
				"handle": "session-handle"
			},
			"worktreeId": "folder:123"
		}
	}`
	var out orcaLaunchOutput
	if err := json.Unmarshal([]byte(rawJSON), &out); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}
	if !out.OK {
		t.Errorf("expected ok = true")
	}
	if out.Result.Outcome.SessionID != "4e08f884-df71-4767-98a0-34c89948713d" {
		t.Errorf("unexpected sessionId: %q", out.Result.Outcome.SessionID)
	}
}

func TestOrcaReadOutputParsing(t *testing.T) {
	rawJSON := `{
		"id": "read-123",
		"ok": true,
		"result": {
			"orcaSessionId": "4e08f884-df71-4767-98a0-34c89948713d",
			"state": "done",
			"entries": [
				{"kind": "message", "role": "user", "text": "hello"},
				{"kind": "message", "role": "assistant", "text": "Hello, world!"}
			]
		}
	}`
	var out orcaReadOutput
	if err := json.Unmarshal([]byte(rawJSON), &out); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}
	if !out.OK {
		t.Errorf("expected ok = true")
	}
	if out.Result.State != "done" {
		t.Errorf("expected state = done, got %q", out.Result.State)
	}
	var assistantText string
	for _, entry := range out.Result.Entries {
		if entry.Role == "assistant" {
			assistantText = entry.Text
		}
	}
	if assistantText != "Hello, world!" {
		t.Errorf("expected assistant text 'Hello, world!', got %q", assistantText)
	}
}

func TestOrcaResumeRejectionDetectable(t *testing.T) {
	if ResumeRejectionUndetectable("orca") {
		t.Errorf("expected ResumeRejectionUndetectable(\"orca\") = false, orca now supports session resumption and rejection detection")
	}
}

func TestOrcaBuildWorkerStartAndSendArgs(t *testing.T) {
	opts := ExecOptions{
		Cwd:           "/workspace/project",
		Model:         "claude",
		ThinkingLevel: "high",
	}
	specFile := "/tmp/spec.txt"
	coord := "term_coord_123"
	startArgs := buildOrcaWorkerStartArgs(specFile, opts, coord, "identity:wt2:local:test")

	// Verify required flags
	joined := strings.Join(startArgs, " ")
	if !strings.Contains(joined, "orchestration worker-start") {
		t.Errorf("expected orchestration worker-start in %v", startArgs)
	}
	if !strings.Contains(joined, "--keep-open") {
		t.Errorf("expected --keep-open in %v", startArgs)
	}
	if !strings.Contains(joined, "--agent claude") {
		t.Errorf("expected --agent claude in %v", startArgs)
	}
	if !strings.Contains(joined, "--from term_coord_123") {
		t.Errorf("expected --from term_coord_123 in %v", startArgs)
	}
	if !strings.Contains(joined, "--effort high") {
		t.Errorf("expected --effort high in %v", startArgs)
	}
	if !strings.Contains(joined, "--worktree identity:wt2:local:test") {
		t.Errorf("expected --worktree selector in %v", startArgs)
	}

	bodyFile := "/tmp/body.txt"
	sendArgs := buildOrcaSendArgs(bodyFile, "ctx_prev_123", coord)
	sendJoined := strings.Join(sendArgs, " ")
	if !strings.Contains(sendJoined, "orchestration send") {
		t.Errorf("expected orchestration send in %v", sendArgs)
	}
	if !strings.Contains(sendJoined, "--to dispatch:ctx_prev_123") {
		t.Errorf("expected --to dispatch:ctx_prev_123 in %v", sendArgs)
	}
	if !strings.Contains(sendJoined, "--from term_coord_123") {
		t.Errorf("expected --from term_coord_123 in %v", sendArgs)
	}
}

func TestOrcaBuildLaunchArgsCustomSelector(t *testing.T) {
	opts := ExecOptions{
		Cwd:   "/workspace/project",
		Model: "pi",
	}
	customSelector := "identity:wt2:local:test-instance-id"
	args := buildOrcaLaunchArgs("test prompt", opts, customSelector)

	foundSelector := false
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--worktree" && args[i+1] == customSelector {
			foundSelector = true
			break
		}
	}
	if !foundSelector {
		t.Errorf("expected --worktree %s in %v", customSelector, args)
	}
}

func TestOrcaWorktreeShowOutputParsing(t *testing.T) {
	rawJSON := `{
		"id": "show-123",
		"ok": true,
		"result": {
			"worktree": {
				"id": "repo-uuid::/home/user/project",
				"path": "/home/user/project",
				"address": {
					"worktree": "identity:wt2:local:instance-uuid"
				}
			}
		}
	}`
	var out orcaWorktreeShowOutput
	if err := json.Unmarshal([]byte(rawJSON), &out); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}
	if !out.OK {
		t.Errorf("expected ok = true")
	}
	if out.Result.Worktree.Address.Worktree != "identity:wt2:local:instance-uuid" {
		t.Errorf("unexpected worktree address: %q", out.Result.Worktree.Address.Worktree)
	}
	if out.Result.Worktree.ID != "repo-uuid::/home/user/project" {
		t.Errorf("unexpected worktree id: %q", out.Result.Worktree.ID)
	}
}

func TestOrcaWorktreeSelectorNotFoundParsing(t *testing.T) {
	rawJSON := `{
		"id": "show-err",
		"ok": false,
		"error": {
			"code": "selector_not_found",
			"message": "selector_not_found"
		}
	}`
	var out orcaWorktreeShowOutput
	if err := json.Unmarshal([]byte(rawJSON), &out); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}
	if out.OK {
		t.Errorf("expected ok = false")
	}
	if out.Error == nil || out.Error.Code != "selector_not_found" {
		t.Errorf("expected error.code = selector_not_found, got %+v", out.Error)
	}
}

func TestOrcaRepoAddOutputParsing(t *testing.T) {
	rawJSON := `{
		"id": "add-123",
		"ok": true,
		"result": {
			"repo": {
				"id": "repo-uuid-456",
				"path": "/workspace/multica-cn",
				"kind": "git"
			}
		}
	}`
	var out orcaRepoAddOutput
	if err := json.Unmarshal([]byte(rawJSON), &out); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}
	if !out.OK {
		t.Errorf("expected ok = true")
	}
	if out.Result.Repo.ID != "repo-uuid-456" || out.Result.Repo.Kind != "git" {
		t.Errorf("unexpected repo output: %+v", out.Result.Repo)
	}
}

func TestOrcaExtractWorktreeSelector(t *testing.T) {
	// Case 1: Address.Worktree present
	out1 := orcaWorktreeShowOutput{
		OK: true,
	}
	out1.Result.Worktree.Address.Worktree = "identity:wt2:local:test-uuid"
	out1.Result.Worktree.ID = "repo-id::/path"
	if sel := extractOrcaWorktreeSelector(out1, "/path"); sel != "identity:wt2:local:test-uuid" {
		t.Errorf("expected identity:wt2:local:test-uuid, got %q", sel)
	}

	// Case 2: Only Worktree.ID present
	out2 := orcaWorktreeShowOutput{
		OK: true,
	}
	out2.Result.Worktree.ID = "repo-id::/path"
	if sel := extractOrcaWorktreeSelector(out2, "/path"); sel != "id:repo-id::/path" {
		t.Errorf("expected id:repo-id::/path, got %q", sel)
	}

	// Case 3: Neither present
	out3 := orcaWorktreeShowOutput{
		OK: true,
	}
	if sel := extractOrcaWorktreeSelector(out3, "/custom/path"); sel != "path:/custom/path" {
		t.Errorf("expected path:/custom/path, got %q", sel)
	}
}

func TestOrcaFindEnclosingGitRoot(t *testing.T) {
	tmpDir := t.TempDir()
	gitDir := filepath.Join(tmpDir, "repo")
	subDir := filepath.Join(gitDir, "pkg", "sub")
	if err := os.MkdirAll(filepath.Join(gitDir, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatal(err)
	}

	found := findEnclosingGitRoot(subDir)
	if found != gitDir {
		t.Errorf("findEnclosingGitRoot(%q) = %q, want %q", subDir, found, gitDir)
	}

	// Non-git folder
	nonGit := filepath.Join(tmpDir, "other")
	if err := os.MkdirAll(nonGit, 0755); err != nil {
		t.Fatal(err)
	}
	if foundNon := findEnclosingGitRoot(nonGit); foundNon != "" {
		t.Errorf("expected empty string for non-git folder, got %q", foundNon)
	}
}

func TestOrcaReadOutputStreamingToDone(t *testing.T) {
	tmpDir := t.TempDir()
	counterFile := filepath.Join(tmpDir, "counter")
	fakeOrca := filepath.Join(tmpDir, "fake-orca")

	script := `#!/bin/sh
if [ "$1" = "terminal" ] && [ "$2" = "create" ]; then
  echo '{"id":"t-1","ok":true,"result":{"handle":"term_coord_123"}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && [ "$2" = "worker-start" ]; then
  echo '{"id":"start-1","ok":true,"result":{"dispatchId":"session-abc-123","taskId":"task-123","terminal":"structworker_123","keptOpen":true}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && [ "$2" = "worker-read" ]; then
  CNT=0
  if [ -f "` + counterFile + `" ]; then
    CNT=$(cat "` + counterFile + `")
  fi
  CNT=$((CNT + 1))
  echo "$CNT" > "` + counterFile + `"

  if [ "$CNT" -eq 1 ]; then
    echo '{"id":"read-1","ok":true,"result":{"dispatchId":"session-abc-123","transcript":{"messages":[{"role":"assistant","blocks":[{"type":"text","text":"orca"}]}]},"status":{"worker":"running","liveness":"live"}}}'
    exit 0
  else
    echo '{"id":"read-2","ok":true,"result":{"dispatchId":"session-abc-123","transcript":{"messages":[{"role":"assistant","blocks":[{"type":"text","text":"orca backend smoke completed successfully"}]}]},"status":{"worker":"succeeded","liveness":"live"},"projection":{"stage":{"detail":"settled"}}}}'
    exit 0
  fi
fi

if [ "$1" = "orchestration" ] && ([ "$2" = "worker-stop" ] || [ "$2" = "worker-release" ]); then
  echo '{"id":"stop-1","ok":true,"result":{"dispatchId":"session-abc-123"}}'
  exit 0
fi

if [ "$1" = "worktree" ] && [ "$2" = "show" ]; then
  echo '{"id":"wt-1","ok":true,"result":{"worktree":{"id":"wt-123","address":{"worktree":"identity:wt2:local:test"}}}}'
  exit 0
fi

exit 1
`
	writeTestExecutable(t, fakeOrca, []byte(script))

	cfg := Config{
		ExecutablePath: fakeOrca,
	}
	backend := &orcaBackend{cfg: cfg}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, err := backend.Execute(ctx, "smoke prompt", ExecOptions{
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("backend.Execute failed: %v", err)
	}

	var receivedTexts []string
	var finalResult Result
	for {
		select {
		case msg, ok := <-sess.Messages:
			if !ok {
				sess.Messages = nil
				break
			}
			if msg.Type == MessageText {
				receivedTexts = append(receivedTexts, msg.Content)
			}
		case res, ok := <-sess.Result:
			if !ok {
				sess.Result = nil
				break
			}
			finalResult = res
		}
		if sess.Messages == nil && sess.Result == nil {
			break
		}
	}

	if finalResult.Status != "completed" {
		t.Errorf("expected status 'completed', got %q (err: %s)", finalResult.Status, finalResult.Error)
	}
	expectedOutput := "orca backend smoke completed successfully"
	if finalResult.Output != expectedOutput {
		t.Errorf("expected final output %q, got %q", expectedOutput, finalResult.Output)
	}
	if finalResult.SessionID != "session-abc-123" {
		t.Errorf("expected session id 'session-abc-123', got %q", finalResult.SessionID)
	}

	// Verify streaming intermediate text "orca" was received before final output
	foundInitialStream := false
	for _, txt := range receivedTexts {
		if txt == "orca" {
			foundInitialStream = true
		}
	}
	if !foundInitialStream {
		t.Errorf("expected initial streamed fragment 'orca' in received texts: %v", receivedTexts)
	}
}

func TestOrcaReadOutputFailed(t *testing.T) {
	tmpDir := t.TempDir()
	fakeOrca := filepath.Join(tmpDir, "fake-orca")

	script := `#!/bin/sh
if [ "$1" = "terminal" ] && [ "$2" = "create" ]; then
  echo '{"id":"t-1","ok":true,"result":{"handle":"term_coord_123"}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && [ "$2" = "worker-start" ]; then
  echo '{"id":"start-1","ok":true,"result":{"dispatchId":"session-fail-123","taskId":"task-fail","terminal":"structworker_fail","keptOpen":true}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && [ "$2" = "worker-read" ]; then
  echo '{"id":"read-1","ok":true,"result":{"dispatchId":"session-fail-123","transcript":{"messages":[{"role":"assistant","blocks":[{"type":"text","text":"internal agent error"}]}]},"status":{"worker":"failed"}}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && ([ "$2" = "worker-stop" ] || [ "$2" = "worker-release" ]); then
  echo '{"id":"stop-1","ok":true,"result":{"dispatchId":"session-fail-123"}}'
  exit 0
fi

if [ "$1" = "worktree" ] && [ "$2" = "show" ]; then
  echo '{"id":"wt-1","ok":true,"result":{"worktree":{"id":"wt-123","address":{"worktree":"identity:wt2:local:test"}}}}'
  exit 0
fi

exit 1
`
	writeTestExecutable(t, fakeOrca, []byte(script))

	cfg := Config{
		ExecutablePath: fakeOrca,
	}
	backend := &orcaBackend{cfg: cfg}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, err := backend.Execute(ctx, "fail prompt", ExecOptions{
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("backend.Execute failed: %v", err)
	}

	var finalResult Result
	for res := range sess.Result {
		finalResult = res
	}

	if finalResult.Status != "failed" {
		t.Errorf("expected status 'failed', got %q", finalResult.Status)
	}
	if !strings.Contains(finalResult.Error, "internal agent error") {
		t.Errorf("expected error to mention 'internal agent error', got %q", finalResult.Error)
	}
}

func TestOrcaReadOutputSettled(t *testing.T) {
	tmpDir := t.TempDir()
	fakeOrca := filepath.Join(tmpDir, "fake-orca")

	script := `#!/bin/sh
if [ "$1" = "terminal" ] && [ "$2" = "create" ]; then
  echo '{"id":"t-1","ok":true,"result":{"handle":"term_coord_123"}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && [ "$2" = "worker-start" ]; then
  echo '{"id":"start-1","ok":true,"result":{"dispatchId":"session-settled-123","taskId":"task-settled","terminal":"structworker_settled","keptOpen":true}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && [ "$2" = "worker-read" ]; then
  echo '{"id":"read-1","ok":true,"result":{"dispatchId":"session-settled-123","transcript":{"messages":[{"role":"assistant","blocks":[{"type":"text","text":"settled output"}]}]},"projection":{"stage":{"detail":"settled"}},"status":{"worker":"ready"}}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && ([ "$2" = "worker-stop" ] || [ "$2" = "worker-release" ]); then
  echo '{"id":"stop-1","ok":true,"result":{"dispatchId":"session-settled-123"}}'
  exit 0
fi

if [ "$1" = "worktree" ] && [ "$2" = "show" ]; then
  echo '{"id":"wt-1","ok":true,"result":{"worktree":{"id":"wt-123","address":{"worktree":"identity:wt2:local:test"}}}}'
  exit 0
fi

exit 1
`
	writeTestExecutable(t, fakeOrca, []byte(script))

	cfg := Config{ExecutablePath: fakeOrca}
	backend := &orcaBackend{cfg: cfg}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, err := backend.Execute(ctx, "settled prompt", ExecOptions{
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("backend.Execute failed: %v", err)
	}

	var finalResult Result
	for res := range sess.Result {
		finalResult = res
	}

	if finalResult.Status != "completed" {
		t.Errorf("expected status 'completed' for settled state, got %q", finalResult.Status)
	}
	if finalResult.Output != "settled output" {
		t.Errorf("expected output 'settled output', got %q", finalResult.Output)
	}
}

func TestOrcaReadOutputCancelledState(t *testing.T) {
	tmpDir := t.TempDir()
	fakeOrca := filepath.Join(tmpDir, "fake-orca")

	script := `#!/bin/sh
if [ "$1" = "terminal" ] && [ "$2" = "create" ]; then
  echo '{"id":"t-1","ok":true,"result":{"handle":"term_coord_123"}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && [ "$2" = "worker-start" ]; then
  echo '{"id":"start-1","ok":true,"result":{"dispatchId":"session-cancel-123","taskId":"task-cancel","terminal":"structworker_cancel","keptOpen":true}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && [ "$2" = "worker-read" ]; then
  echo '{"id":"read-1","ok":true,"result":{"dispatchId":"session-cancel-123","transcript":{"messages":[{"role":"assistant","blocks":[{"type":"text","text":"cancelled by user"}]}]},"projection":{"outcome":"cancelled"}}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && ([ "$2" = "worker-stop" ] || [ "$2" = "worker-release" ]); then
  echo '{"id":"stop-1","ok":true,"result":{"dispatchId":"session-cancel-123"}}'
  exit 0
fi

if [ "$1" = "worktree" ] && [ "$2" = "show" ]; then
  echo '{"id":"wt-1","ok":true,"result":{"worktree":{"id":"wt-123","address":{"worktree":"identity:wt2:local:test"}}}}'
  exit 0
fi

exit 1
`
	writeTestExecutable(t, fakeOrca, []byte(script))

	cfg := Config{ExecutablePath: fakeOrca}
	backend := &orcaBackend{cfg: cfg}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, err := backend.Execute(ctx, "cancel prompt", ExecOptions{
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("backend.Execute failed: %v", err)
	}

	var finalResult Result
	for res := range sess.Result {
		finalResult = res
	}

	if finalResult.Status != "cancelled" {
		t.Errorf("expected status 'cancelled', got %q", finalResult.Status)
	}
}

func TestOrcaReadOutputTimeout(t *testing.T) {
	tmpDir := t.TempDir()
	fakeOrca := filepath.Join(tmpDir, "fake-orca")

	script := `#!/bin/sh
if [ "$1" = "terminal" ] && [ "$2" = "create" ]; then
  echo '{"id":"t-1","ok":true,"result":{"handle":"term_coord_123"}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && [ "$2" = "worker-start" ]; then
  echo '{"id":"start-1","ok":true,"result":{"dispatchId":"session-timeout-123","taskId":"task-timeout","terminal":"structworker_timeout","keptOpen":true}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && [ "$2" = "worker-read" ]; then
  echo '{"id":"read-1","ok":true,"result":{"dispatchId":"session-timeout-123","transcript":{"messages":[{"role":"assistant","blocks":[{"type":"text","text":"still working..."}]}]},"status":{"worker":"running"}}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && ([ "$2" = "worker-stop" ] || [ "$2" = "worker-release" ]); then
  echo '{"id":"stop-1","ok":true,"result":{"dispatchId":"session-timeout-123"}}'
  exit 0
fi

if [ "$1" = "worktree" ] && [ "$2" = "show" ]; then
  echo '{"id":"wt-1","ok":true,"result":{"worktree":{"id":"wt-123","address":{"worktree":"identity:wt2:local:test"}}}}'
  exit 0
fi

exit 1
`
	writeTestExecutable(t, fakeOrca, []byte(script))

	cfg := Config{
		ExecutablePath: fakeOrca,
	}
	backend := &orcaBackend{cfg: cfg}

	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()

	sess, err := backend.Execute(ctx, "timeout prompt", ExecOptions{
		Timeout: 1200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("backend.Execute failed: %v", err)
	}

	var finalResult Result
	for res := range sess.Result {
		finalResult = res
	}

	if finalResult.Status != "timeout" && finalResult.Status != "cancelled" {
		t.Errorf("expected status 'timeout' or 'cancelled', got %q", finalResult.Status)
	}
}

func TestOrcaWorktreeAutoRegisterAndCleanup(t *testing.T) {
	resetOrcaWorktreeStateForTest()
	tmpDir := t.TempDir()
	fakeOrca := filepath.Join(tmpDir, "fake-orca")
	repoAddedFile := filepath.Join(tmpDir, "repo_added")
	setupDeletedFile := filepath.Join(tmpDir, "setup_deleted")

	registeredDir := filepath.Join(tmpDir, "registered-dir")
	_ = os.MkdirAll(registeredDir, 0755)
	autoDir := filepath.Join(tmpDir, "auto-register-dir")
	_ = os.MkdirAll(autoDir, 0755)

	script := `#!/bin/sh
if [ "$1" = "terminal" ] && [ "$2" = "create" ]; then
  echo '{"id":"t-1","ok":true,"result":{"handle":"term_coord_auto"}}'
  exit 0
fi

if [ "$1" = "terminal" ] && [ "$2" = "close" ]; then
  echo '{"id":"t-close-1","ok":true,"result":{"handle":"term_coord_auto"}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && [ "$2" = "worker-start" ]; then
  echo '{"id":"start-1","ok":true,"result":{"dispatchId":"session-auto-123","taskId":"task-auto","terminal":"structworker_auto","keptOpen":true}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && [ "$2" = "worker-read" ]; then
  echo '{"id":"read-1","ok":true,"result":{"dispatchId":"session-auto-123","transcript":{"messages":[{"role":"assistant","blocks":[{"type":"text","text":"ok"}]}]},"projection":{"stage":{"detail":"settled"}}}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && ([ "$2" = "worker-stop" ] || [ "$2" = "worker-release" ]); then
  echo '{"id":"stop-1","ok":true,"result":{"dispatchId":"session-auto-123"}}'
  exit 0
fi

if [ "$1" = "worktree" ] && [ "$2" = "show" ]; then
  for arg in "$@"; do
    case "$arg" in
      *registered-dir*)
        echo '{"id":"wt-1","ok":true,"result":{"worktree":{"id":"wt-registered","repoId":"repo-registered","address":{"worktree":"identity:wt2:local:registered"}}}}'
        exit 0
        ;;
      *auto-register-dir*)
        if [ -f "` + repoAddedFile + `" ]; then
          echo '{"id":"wt-2","ok":true,"result":{"worktree":{"id":"wt-auto-123","repoId":"repo-auto-123","address":{"worktree":"identity:wt2:local:testauto"}}}}'
          exit 0
        fi
        ;;
    esac
  done
  echo '{"id":"wt-err","ok":false,"error":{"code":"selector_not_found","message":"not found"}}'
  exit 0
fi

if [ "$1" = "repo" ] && [ "$2" = "add" ]; then
  touch "` + repoAddedFile + `"
  echo '{"id":"add-1","ok":true,"result":{"repo":{"id":"repo-auto-123","path":"` + autoDir + `","kind":"folder"}}}'
  exit 0
fi

if [ "$1" = "project" ] && [ "$2" = "setup-delete" ]; then
  touch "` + setupDeletedFile + `"
  echo '{"id":"del-1","ok":true,"result":{"setup":{"id":"repo-auto-123"}}}'
  exit 0
fi

exit 1
`
	writeTestExecutable(t, fakeOrca, []byte(script))

	cfg := Config{
		ExecutablePath: fakeOrca,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Existing pre-registered directory must return nil cleanup (ownership preserved)
	regSelector, regCleanup, err := resolveOrcaWorktreeSelector(ctx, fakeOrca, registeredDir, cfg)
	if err != nil {
		t.Fatalf("resolveOrcaWorktreeSelector failed for registeredDir: %v", err)
	}
	if regSelector != "identity:wt2:local:registered" {
		t.Errorf("expected identity:wt2:local:registered, got %q", regSelector)
	}
	if regCleanup != nil {
		t.Errorf("expected nil cleanup for pre-registered directory, got non-nil")
	}

	// 2. Unregistered directory auto-registers, returns non-nil cleanup
	autoSelector, autoCleanup, err := resolveOrcaWorktreeSelector(ctx, fakeOrca, autoDir, cfg)
	if err != nil {
		t.Fatalf("resolveOrcaWorktreeSelector failed for autoDir: %v", err)
	}
	if autoSelector != "identity:wt2:local:testauto" {
		t.Errorf("expected identity:wt2:local:testauto, got %q", autoSelector)
	}
	if autoCleanup == nil {
		t.Fatalf("expected non-nil cleanup for dynamically registered directory, got nil")
	}

	// Calling cleanup triggers project setup-delete
	autoCleanup()
	if _, err := os.Stat(setupDeletedFile); err != nil {
		t.Fatalf("expected setup-delete to be invoked by cleanup, but file not found: %v", err)
	}

	// Verify idempotency (calling cleanup second time does not fail)
	autoCleanup()

	// Reset state for Execute test
	_ = os.Remove(setupDeletedFile)
	_ = os.Remove(repoAddedFile)
	resetOrcaWorktreeStateForTest()

	backend := &orcaBackend{cfg: cfg}
	sess, err := backend.Execute(ctx, "execute test", ExecOptions{
		Cwd:     autoDir,
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("backend.Execute failed: %v", err)
	}

	finalRes := <-sess.Result
	if finalRes.Status != "completed" {
		t.Fatalf("expected completed status, got %s (err: %s)", finalRes.Status, finalRes.Error)
	}

	// Stopping session triggers teardown and setup-delete for dynamic lease
	if err := backend.StopSession(ctx, finalRes.SessionID); err != nil {
		t.Fatalf("StopSession failed: %v", err)
	}
	if _, err := os.Stat(setupDeletedFile); err != nil {
		t.Fatalf("expected StopSession to trigger setup-delete, but file not found: %v", err)
	}
}

func TestOrcaContinuousSessionWarmReuse(t *testing.T) {
	resetOrcaWorktreeStateForTest()
	tmpDir := t.TempDir()
	fakeOrca := filepath.Join(tmpDir, "fake-orca")

	script := `#!/bin/sh
if [ "$1" = "terminal" ] && [ "$2" = "create" ]; then
  echo '{"id":"t-1","ok":true,"result":{"handle":"term_coord_123"}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && [ "$2" = "worker-start" ]; then
  echo '{"id":"start-1","ok":true,"result":{"dispatchId":"ctx_round1_123","taskId":"task-123","terminal":"structworker_123","keptOpen":true}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && [ "$2" = "worker-show" ]; then
  echo '{"id":"show-1","ok":true,"result":{"dispatch":{"id":"ctx_round1_123","state":"succeeded","stage":"settled","liveness":"live","terminalState":"retained"}}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && [ "$2" = "send" ]; then
  echo '{"id":"send-1","ok":true,"result":{"delivery":"follow_up","followUpOf":"ctx_round1_123","dispatchId":"ctx_round2_456","terminal":"structworker_123"}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && [ "$2" = "worker-read" ]; then
  for arg in "$@"; do
    case "$arg" in
      *ctx_round1_123*)
        echo '{"id":"read-1","ok":true,"result":{"dispatchId":"ctx_round1_123","transcript":{"messages":[{"role":"assistant","blocks":[{"type":"text","text":"round 1 initial complete"}]}]},"projection":{"stage":{"detail":"settled"}}}}'
        exit 0
        ;;
      *ctx_round2_456*)
        echo '{"id":"read-2","ok":true,"result":{"dispatchId":"ctx_round2_456","transcript":{"messages":[{"role":"assistant","blocks":[{"type":"text","text":"round 2 warm reuse complete"}]}]},"projection":{"stage":{"detail":"settled"}}}}'
        exit 0
        ;;
    esac
  done
fi

if [ "$1" = "orchestration" ] && ([ "$2" = "worker-stop" ] || [ "$2" = "worker-release" ]); then
  echo '{"id":"stop-1","ok":true,"result":{"dispatchId":"ctx_round2_456"}}'
  exit 0
fi

if [ "$1" = "worktree" ] && [ "$2" = "show" ]; then
  echo '{"id":"wt-1","ok":true,"result":{"worktree":{"id":"wt-123","address":{"worktree":"identity:wt2:local:test"}}}}'
  exit 0
fi

exit 1
`
	writeTestExecutable(t, fakeOrca, []byte(script))
	cfg := Config{ExecutablePath: fakeOrca}
	backend := &orcaBackend{cfg: cfg}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Round 1 cold start
	sess1, err := backend.Execute(ctx, "start round 1", ExecOptions{
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("round 1 execute failed: %v", err)
	}
	res1 := <-sess1.Result
	if res1.Status != "completed" || res1.SessionID != "ctx_round1_123" {
		t.Fatalf("round 1 failed: status=%s session=%s", res1.Status, res1.SessionID)
	}
	if res1.Output != "round 1 initial complete" {
		t.Fatalf("round 1 output mismatch: %q", res1.Output)
	}

	// 2. Round 2 warm resume
	sess2, err := backend.Execute(ctx, "continue round 2", ExecOptions{
		ResumeSessionID: res1.SessionID,
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("round 2 execute failed: %v", err)
	}
	res2 := <-sess2.Result
	if res2.Status != "completed" || res2.SessionID != "ctx_round2_456" {
		t.Fatalf("round 2 failed: status=%s session=%s", res2.Status, res2.SessionID)
	}
	if res2.Output != "round 2 warm reuse complete" {
		t.Fatalf("round 2 output mismatch: %q", res2.Output)
	}

	// 3. Stop session cleanly
	if err := backend.StopSession(ctx, res2.SessionID); err != nil {
		t.Fatalf("StopSession failed: %v", err)
	}
}

func TestOrcaResumeRejectionOnDeadWorker(t *testing.T) {
	resetOrcaWorktreeStateForTest()
	tmpDir := t.TempDir()
	fakeOrca := filepath.Join(tmpDir, "fake-orca")

	script := `#!/bin/sh
if [ "$1" = "terminal" ] && [ "$2" = "create" ]; then
  echo '{"id":"t-1","ok":true,"result":{"handle":"term_coord_123"}}'
  exit 0
fi

if [ "$1" = "orchestration" ] && [ "$2" = "worker-show" ]; then
  # Worker is dead
  echo '{"id":"show-1","ok":true,"result":{"dispatch":{"id":"ctx_dead_123","state":"failed","stage":"settled","liveness":"dead","terminalState":"closed"}}}'
  exit 0
fi

if [ "$1" = "worktree" ] && [ "$2" = "show" ]; then
  echo '{"id":"wt-1","ok":true,"result":{"worktree":{"id":"wt-123","address":{"worktree":"identity:wt2:local:test"}}}}'
  exit 0
fi

exit 1
`
	writeTestExecutable(t, fakeOrca, []byte(script))
	cfg := Config{ExecutablePath: fakeOrca}
	backend := &orcaBackend{cfg: cfg}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, err := backend.Execute(ctx, "prompt", ExecOptions{
		ResumeSessionID: "ctx_dead_123",
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	res := <-sess.Result
	if res.Status != "failed" {
		t.Fatalf("expected failed status on dead worker resume, got %s", res.Status)
	}
	if !res.ResumeRejected {
		t.Fatalf("expected ResumeRejected=true on dead worker resume, got false")
	}
}

func TestOrcaWorktreeConcurrencyLease(t *testing.T) {
	resetOrcaWorktreeStateForTest()
	tmpDir := t.TempDir()
	fakeOrca := filepath.Join(tmpDir, "fake-orca")
	repoActiveFile := filepath.Join(tmpDir, "repo_active")
	repoAddTotalFile := filepath.Join(tmpDir, "repo_add_total")
	setupDeleteCountFile := filepath.Join(tmpDir, "setup_delete_count")
	autoDir := filepath.Join(tmpDir, "auto-dir")
	_ = os.MkdirAll(autoDir, 0755)

	script := `#!/bin/sh
if [ "$1" = "worktree" ] && [ "$2" = "show" ]; then
  if [ -f "` + repoActiveFile + `" ]; then
    echo '{"id":"wt-1","ok":true,"result":{"worktree":{"id":"wt-100","repoId":"repo-100","address":{"worktree":"identity:wt2:local:testconcurrent"}}}}'
    exit 0
  fi
  echo '{"id":"wt-err","ok":false,"error":{"code":"selector_not_found","message":"not found"}}'
  exit 0
fi

if [ "$1" = "repo" ] && [ "$2" = "add" ]; then
  touch "` + repoActiveFile + `"
  echo 1 >> "` + repoAddTotalFile + `"
  echo '{"id":"add-1","ok":true,"result":{"repo":{"id":"repo-100","path":"` + autoDir + `","kind":"folder"}}}'
  exit 0
fi

if [ "$1" = "project" ] && [ "$2" = "setup-delete" ]; then
  rm -f "` + repoActiveFile + `"
  echo 1 >> "` + setupDeleteCountFile + `"
  echo '{"id":"del-1","ok":true,"result":{"setup":{"id":"repo-100"}}}'
  exit 0
fi

exit 1
`
	writeTestExecutable(t, fakeOrca, []byte(script))
	cfg := Config{ExecutablePath: fakeOrca}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	readLines := func(path string) int {
		data, err := os.ReadFile(path)
		if err != nil {
			return 0
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		count := 0
		for _, l := range lines {
			if strings.TrimSpace(l) != "" {
				count++
			}
		}
		return count
	}

	// 1. Run A resolves selector, triggers dynamic registration
	selA, cleanupA, err := resolveOrcaWorktreeSelector(ctx, fakeOrca, autoDir, cfg)
	if err != nil {
		t.Fatalf("resolveOrcaWorktreeSelector failed for Run A: %v", err)
	}
	if selA != "identity:wt2:local:testconcurrent" {
		t.Errorf("expected identity:wt2:local:testconcurrent, got %q", selA)
	}
	if cleanupA == nil {
		t.Fatalf("expected non-nil cleanup for Run A")
	}
	if cnt := readLines(repoAddTotalFile); cnt != 1 {
		t.Fatalf("expected 1 repo add, got %d", cnt)
	}

	// 2. Run B concurrently resolves selector on the same directory:
	// must get the same selector and its own non-nil cleanup lease, without re-adding repo
	selB, cleanupB, err := resolveOrcaWorktreeSelector(ctx, fakeOrca, autoDir, cfg)
	if err != nil {
		t.Fatalf("resolveOrcaWorktreeSelector failed for Run B: %v", err)
	}
	if selB != selA {
		t.Errorf("expected Run B to match Run A selector %q, got %q", selA, selB)
	}
	if cleanupB == nil {
		t.Fatalf("expected non-nil cleanup for Run B")
	}
	if cnt := readLines(repoAddTotalFile); cnt != 1 {
		t.Fatalf("expected repo add count to stay 1, got %d", cnt)
	}

	// 3. Run A finishes and releases its lease: setup must NOT be deleted because Run B still holds it
	cleanupA()
	if cnt := readLines(setupDeleteCountFile); cnt != 0 {
		t.Fatalf("setup was deleted prematurely while Run B still holds lease (del count: %d)", cnt)
	}

	// Calling cleanupA again (idempotent)
	cleanupA()
	if cnt := readLines(setupDeleteCountFile); cnt != 0 {
		t.Fatalf("idempotent cleanupA called setup-delete (del count: %d)", cnt)
	}

	// 4. Run B finishes and releases its lease: last holder released, setup-delete MUST be called now
	cleanupB()
	if cnt := readLines(setupDeleteCountFile); cnt != 1 {
		t.Fatalf("expected exactly 1 setup-delete after all leases released, got %d", cnt)
	}

	// Calling cleanupB again (idempotent)
	cleanupB()
	if cnt := readLines(setupDeleteCountFile); cnt != 1 {
		t.Fatalf("expected setup-delete count to remain 1, got %d", cnt)
	}

	// 5. Subsequent Run C arrives on the now-cleared directory: registers a fresh lease cleanly
	selC, cleanupC, err := resolveOrcaWorktreeSelector(ctx, fakeOrca, autoDir, cfg)
	if err != nil {
		t.Fatalf("resolveOrcaWorktreeSelector failed for Run C: %v", err)
	}
	if selC != selA {
		t.Errorf("expected Run C selector %q, got %q", selA, selC)
	}
	if cnt := readLines(repoAddTotalFile); cnt != 2 {
		t.Fatalf("expected repo add count 2 for fresh lease, got %d", cnt)
	}
	cleanupC()
	if cnt := readLines(setupDeleteCountFile); cnt != 2 {
		t.Fatalf("expected setup-delete count 2 after Run C releases, got %d", cnt)
	}
}

func TestOrcaCrossDirectoryResumeRejected(t *testing.T) {
	resetOrcaWorktreeStateForTest()
	tmpDir := t.TempDir()
	dirA := filepath.Join(tmpDir, "repo-a")
	dirB := filepath.Join(tmpDir, "repo-b")
	_ = os.MkdirAll(dirA, 0755)
	_ = os.MkdirAll(dirB, 0755)

	orcaSessionMu.Lock()
	orcaActiveSessions["session-repo-a"] = &orcaActiveSession{
		dispatchID: "session-repo-a",
		targetDir:  dirA,
		selector:   "path:" + dirA,
		createdAt:  time.Now(),
	}
	orcaSessionMu.Unlock()

	fakeOrca := filepath.Join(tmpDir, "fake-orca")
	script := `#!/bin/sh
if [ "$1" = "terminal" ] && [ "$2" = "create" ]; then
  echo '{"id":"t-1","ok":true,"result":{"handle":"term_coord_123"}}'
  exit 0
fi
if [ "$1" = "worktree" ] && [ "$2" = "show" ]; then
  echo '{"id":"wt-1","ok":true,"result":{"worktree":{"id":"wt-123","address":{"worktree":"path:'"$dirB"'"}}}}'
  exit 0
fi
exit 0
`
	writeTestExecutable(t, fakeOrca, []byte(script))
	backend := &orcaBackend{cfg: Config{ExecutablePath: fakeOrca}}

	sess, err := backend.Execute(context.Background(), "test prompt", ExecOptions{
		Cwd:             dirB,
		ResumeSessionID: "session-repo-a",
	})
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}

	res := <-sess.Result
	if res.Status != "failed" || !res.ResumeRejected {
		t.Fatalf("expected failed with ResumeRejected=true on cross-directory resume, got status=%s rejected=%v", res.Status, res.ResumeRejected)
	}
	if !strings.Contains(res.Error, "cannot resume in") {
		t.Errorf("expected error message to explain cross-directory mismatch, got: %s", res.Error)
	}
}

func TestOrcaConcurrentSessionBusyRejection(t *testing.T) {
	resetOrcaWorktreeStateForTest()
	tmpDir := t.TempDir()
	testDir := filepath.Join(tmpDir, "test-repo")
	_ = os.MkdirAll(testDir, 0755)

	orcaSessionMu.Lock()
	orcaActiveSessions["busy-session-123"] = &orcaActiveSession{
		dispatchID: "busy-session-123",
		targetDir:  testDir,
		selector:   "path:" + testDir,
		createdAt:  time.Now(),
		busy:       true, // Session is already executing
	}
	orcaSessionMu.Unlock()

	fakeOrca := filepath.Join(tmpDir, "fake-orca")
	script := `#!/bin/sh
if [ "$1" = "terminal" ] && [ "$2" = "create" ]; then
  echo '{"id":"t-1","ok":true,"result":{"handle":"term_coord_123"}}'
  exit 0
fi
if [ "$1" = "worktree" ] && [ "$2" = "show" ]; then
  echo '{"id":"wt-1","ok":true,"result":{"worktree":{"id":"wt-123","address":{"worktree":"path:'"$testDir"'"}}}}'
  exit 0
fi
exit 0
`
	writeTestExecutable(t, fakeOrca, []byte(script))
	backend := &orcaBackend{cfg: Config{ExecutablePath: fakeOrca}}

	sess, err := backend.Execute(context.Background(), "concurrent prompt", ExecOptions{
		Cwd:             testDir,
		ResumeSessionID: "busy-session-123",
	})
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}

	res := <-sess.Result
	if res.Status != "failed" || !res.ResumeRejected {
		t.Fatalf("expected failed with ResumeRejected=true on busy session, got status=%s rejected=%v", res.Status, res.ResumeRejected)
	}
	if !strings.Contains(res.Error, "currently busy") {
		t.Errorf("expected error message to state session is busy, got: %s", res.Error)
	}
}

func TestOrcaCancelledStateRejection(t *testing.T) {
	resetOrcaWorktreeStateForTest()
	tmpDir := t.TempDir()
	fakeOrca := filepath.Join(tmpDir, "fake-orca")

	script := `#!/bin/sh
if [ "$1" = "terminal" ] && [ "$2" = "create" ]; then
  echo '{"id":"t-1","ok":true,"result":{"handle":"term_coord_123"}}'
  exit 0
fi
if [ "$1" = "orchestration" ] && [ "$2" = "worker-show" ]; then
  echo '{"id":"show-1","ok":true,"result":{"dispatchId":"ctx_cancelled_123","state":"cancelled","stage":"settled","liveness":"live","terminalState":"retained"}}'
  exit 0
fi
if [ "$1" = "worktree" ] && [ "$2" = "show" ]; then
  echo '{"id":"wt-1","ok":true,"result":{"worktree":{"id":"wt-123","address":{"worktree":"identity:wt:test"}}}}'
  exit 0
fi
exit 1
`
	writeTestExecutable(t, fakeOrca, []byte(script))
	backend := &orcaBackend{cfg: Config{ExecutablePath: fakeOrca}}

	sess, err := backend.Execute(context.Background(), "prompt", ExecOptions{
		ResumeSessionID: "ctx_cancelled_123",
	})
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}

	res := <-sess.Result
	if res.Status != "failed" || !res.ResumeRejected {
		t.Fatalf("expected failed with ResumeRejected=true on cancelled worker state, got status=%s rejected=%v", res.Status, res.ResumeRejected)
	}
}

func TestOrcaContextTimeoutDistinction(t *testing.T) {
	resetOrcaWorktreeStateForTest()
	tmpDir := t.TempDir()
	fakeOrca := filepath.Join(tmpDir, "fake-orca")
	stoppedFile := filepath.Join(tmpDir, "worker_stopped")
	releasedFile := filepath.Join(tmpDir, "worker_released")

	script := `#!/bin/sh
if [ "$1" = "terminal" ] && [ "$2" = "create" ]; then
  echo '{"id":"t-1","ok":true,"result":{"handle":"term_coord_123"}}'
  exit 0
fi
if [ "$1" = "orchestration" ] && [ "$2" = "worker-start" ]; then
  echo '{"id":"start-1","ok":true,"result":{"dispatchId":"session-timeout-dist-123","taskId":"task-timeout","terminal":"structworker_t","keptOpen":true}}'
  exit 0
fi
if [ "$1" = "orchestration" ] && [ "$2" = "worker-read" ]; then
  # Still running
  echo '{"id":"read-1","ok":true,"result":{"dispatchId":"session-timeout-dist-123","transcript":{"messages":[]},"projection":{"stage":{"detail":"working"}}}}'
  exit 0
fi
if [ "$1" = "orchestration" ] && [ "$2" = "worker-stop" ]; then
  touch "` + stoppedFile + `"
  echo '{"id":"stop-1","ok":true,"result":{"dispatchId":"session-timeout-dist-123"}}'
  exit 0
fi
if [ "$1" = "orchestration" ] && [ "$2" = "worker-release" ]; then
  touch "` + releasedFile + `"
  echo '{"id":"rel-1","ok":true,"result":{"dispatchId":"session-timeout-dist-123"}}'
  exit 0
fi
if [ "$1" = "worktree" ] && [ "$2" = "show" ]; then
  echo '{"id":"wt-1","ok":true,"result":{"worktree":{"id":"wt-123","address":{"worktree":"identity:wt:test"}}}}'
  exit 0
fi
exit 1
`
	writeTestExecutable(t, fakeOrca, []byte(script))
	backend := &orcaBackend{cfg: Config{ExecutablePath: fakeOrca}}

	ctx, cancel := context.WithTimeout(context.Background(), 1100*time.Millisecond)
	defer cancel()

	sess, err := backend.Execute(ctx, "timeout test", ExecOptions{
		Timeout: 1100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}

	res := <-sess.Result
	if res.Status != "timeout" {
		t.Fatalf("expected status 'timeout' for deadline exceeded, got %q", res.Status)
	}
	if !strings.Contains(res.Error, "timed out") {
		t.Errorf("expected error message to mention timed out, got: %s", res.Error)
	}

	if _, err := os.Stat(stoppedFile); err != nil {
		t.Errorf("expected worker-stop to be called on timeout")
	}
	if _, err := os.Stat(releasedFile); err != nil {
		t.Errorf("expected worker-release to be called on timeout")
	}
}
