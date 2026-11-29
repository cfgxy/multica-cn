package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// orcaBackend implements Backend by spawning the Stably Orca CLI
// (`orca agent launch ... --json`) and reading assistant output via
// `orca agent read ... --json`.
//
// In current Stably Orca CLI (v1.4.280), session resumption with a new prompt
// is not exposed on the CLI argument surface. Like copilot, antigravity, cursor,
// deveco, and codearts, orca is registered in resumeRejectionUndetectable so
// Multica manages fresh session fallbacks rather than failing silently on an
// unavailable resume.
type orcaBackend struct {
	cfg Config
}

// IsGnomeScreenReader checks if the given path points to the GNOME desktop screen reader
// binary or python script instead of the Stably Orca CLI.
func IsGnomeScreenReader(path string) bool {
	clean := filepath.Clean(path)
	if clean == "/usr/bin/orca" {
		return true
	}
	if data, err := os.ReadFile(clean); err == nil {
		content := string(data)
		if strings.Contains(content, "gnome") || strings.Contains(content, "screen reader") || strings.Contains(content, "orca.orca") {
			return true
		}
	}
	return false
}

func resolveOrcaExecutablePath(cfg Config) (string, error) {
	execPath := strings.TrimSpace(cfg.ExecutablePath)
	if execPath == "" {
		if envPath := strings.TrimSpace(os.Getenv("MULTICA_ORCA_PATH")); envPath != "" {
			execPath = envPath
		}
	}
	if execPath == "" {
		home, _ := os.UserHomeDir()
		if home != "" {
			candidate := filepath.Join(home, ".orca", "cli", "bin", "orca")
			if _, err := os.Stat(candidate); err == nil {
				execPath = candidate
			}
		}
	}
	if execPath == "" {
		execPath = "orca"
	}
	resolved, err := exec.LookPath(execPath)
	if err != nil {
		return "", fmt.Errorf("orca executable not found at %q: %w", execPath, err)
	}
	if IsGnomeScreenReader(resolved) {
		return "", fmt.Errorf("refusing to execute %q: detected GNOME screen reader; configure MULTICA_ORCA_PATH to the Stably Orca CLI (e.g. /home/guxy/.orca/cli/bin/orca)", resolved)
	}
	return resolved, nil
}

func findEnclosingGitRoot(dir string) string {
	curr := filepath.Clean(dir)
	for {
		gitPath := filepath.Join(curr, ".git")
		if _, err := os.Stat(gitPath); err == nil {
			return curr
		}
		parent := filepath.Dir(curr)
		if parent == curr || parent == "" {
			break
		}
		curr = parent
	}
	return ""
}

func isGitWorkspace(path string) bool {
	return findEnclosingGitRoot(path) != ""
}

type orcaDynamicLease struct {
	setupID   string
	selector  string
	targetDir string
	paths     map[string]bool
	refCount  int
}

var (
	orcaWorktreeMu         sync.Mutex
	orcaPreRegisteredCache = make(map[string]string)
	orcaDynamicLeases      = make(map[string]*orcaDynamicLease)
)

func resetOrcaWorktreeStateForTest() {
	orcaWorktreeMu.Lock()
	defer orcaWorktreeMu.Unlock()
	orcaPreRegisteredCache = make(map[string]string)
	orcaDynamicLeases = make(map[string]*orcaDynamicLease)
}

func createLeaseRelease(lease *orcaDynamicLease, execPath string, cfg Config) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			orcaWorktreeMu.Lock()
			defer orcaWorktreeMu.Unlock()

			lease.refCount--
			if lease.refCount > 0 {
				return
			}

			delete(orcaDynamicLeases, lease.targetDir)
			for p := range lease.paths {
				delete(orcaDynamicLeases, p)
			}

			if lease.setupID != "" {
				cleanCtx, cancelClean := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancelClean()
				delCmd := cfg.commandAt(execPath).exec(cleanCtx, "project", "setup-delete", "--setup", lease.setupID, "--force", "--json")
				_, _ = outputOwned(delCmd, cfg.Logger)
			}
		})
	}
}

type orcaWorktreeShowOutput struct {
	ID     string `json:"id"`
	OK     bool   `json:"ok"`
	Result struct {
		Worktree struct {
			ID      string `json:"id"`
			RepoID  string `json:"repoId"`
			Path    string `json:"path"`
			Address struct {
				Worktree string `json:"worktree"`
			} `json:"address"`
		} `json:"worktree"`
	} `json:"result"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type orcaRepoAddOutput struct {
	ID     string `json:"id"`
	OK     bool   `json:"ok"`
	Result struct {
		Repo struct {
			ID   string `json:"id"`
			Path string `json:"path"`
			Kind string `json:"kind"`
		} `json:"repo"`
	} `json:"result"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type orcaRepoListOutput struct {
	ID     string `json:"id"`
	OK     bool   `json:"ok"`
	Result struct {
		Repos []struct {
			ID   string `json:"id"`
			Path string `json:"path"`
		} `json:"repos"`
	} `json:"result"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func extractOrcaWorktreeSelector(out orcaWorktreeShowOutput, defaultPath string) string {
	if out.Result.Worktree.Address.Worktree != "" {
		return out.Result.Worktree.Address.Worktree
	}
	if out.Result.Worktree.ID != "" {
		return "id:" + out.Result.Worktree.ID
	}
	return "path:" + defaultPath
}

// resolveOrcaWorktreeSelector ensures the target directory is known to Orca
// as an active worktree and returns a selector recognized by `orca agent launch`.
// If the directory has not been registered yet, it auto-registers it with `orca repo add`
// and returns a reference-counted cleanup lease function to remove the newly created setup
// when all concurrent runs on the directory have completed.
func resolveOrcaWorktreeSelector(ctx context.Context, execPath, cwd string, cfg Config) (string, func(), error) {
	if cwd == "" {
		return "", nil, nil
	}
	cleanCwd := filepath.Clean(cwd)

	targetDir := cleanCwd
	if gitRoot := findEnclosingGitRoot(cleanCwd); gitRoot != "" {
		targetDir = gitRoot
	}

	orcaWorktreeMu.Lock()
	defer orcaWorktreeMu.Unlock()

	// 1. Check if there is an active dynamic lease for targetDir or cleanCwd
	if lease, ok := orcaDynamicLeases[targetDir]; ok {
		lease.refCount++
		lease.paths[cleanCwd] = true
		orcaDynamicLeases[cleanCwd] = lease
		return lease.selector, createLeaseRelease(lease, execPath, cfg), nil
	}
	if lease, ok := orcaDynamicLeases[cleanCwd]; ok {
		lease.refCount++
		lease.paths[cleanCwd] = true
		return lease.selector, createLeaseRelease(lease, execPath, cfg), nil
	}

	// 2. Check if cleanCwd or targetDir is already known as a pre-registered worktree
	if sel, ok := orcaPreRegisteredCache[cleanCwd]; ok && sel != "" {
		return sel, nil, nil
	}
	if sel, ok := orcaPreRegisteredCache[targetDir]; ok && sel != "" {
		orcaPreRegisteredCache[cleanCwd] = sel
		return sel, nil, nil
	}

	// 3. Probe if cleanCwd directly matches an active Orca worktree
	showCmd := cfg.commandAt(execPath).exec(ctx, "worktree", "show", "--worktree", "path:"+cleanCwd, "--json")
	showBytes, _ := outputOwned(showCmd, cfg.Logger)
	var showOut orcaWorktreeShowOutput
	if err := json.Unmarshal(showBytes, &showOut); err == nil && showOut.OK {
		selector := extractOrcaWorktreeSelector(showOut, cleanCwd)
		orcaPreRegisteredCache[cleanCwd] = selector
		return selector, nil, nil
	}

	// 3b. If cleanCwd is inside a git repo or directory tree, probe its git root
	if targetDir != cleanCwd {
		rootShowCmd := cfg.commandAt(execPath).exec(ctx, "worktree", "show", "--worktree", "path:"+targetDir, "--json")
		rootBytes, _ := outputOwned(rootShowCmd, cfg.Logger)
		var rootShowOut orcaWorktreeShowOutput
		if err := json.Unmarshal(rootBytes, &rootShowOut); err == nil && rootShowOut.OK {
			selector := extractOrcaWorktreeSelector(rootShowOut, targetDir)
			orcaPreRegisteredCache[cleanCwd] = selector
			orcaPreRegisteredCache[targetDir] = selector
			return selector, nil, nil
		}
	}

	// 4. Auto-register only if not found in active worktrees
	kind := "folder"
	if isGitWorkspace(targetDir) {
		kind = "git"
	}
	addCmd := cfg.commandAt(execPath).exec(ctx, "repo", "add", "--path", targetDir, "--kind", kind, "--json")
	addBytes, addErr := outputOwned(addCmd, cfg.Logger)
	var addOut orcaRepoAddOutput
	if addErr != nil || json.Unmarshal(addBytes, &addOut) != nil || !addOut.OK {
		if kind == "git" {
			fallbackCmd := cfg.commandAt(execPath).exec(ctx, "repo", "add", "--path", targetDir, "--kind", "folder", "--json")
			addBytes, _ = outputOwned(fallbackCmd, cfg.Logger)
			_ = json.Unmarshal(addBytes, &addOut)
		}
	}

	// 5. Re-verify after registration
	reShowCmd := cfg.commandAt(execPath).exec(ctx, "worktree", "show", "--worktree", "path:"+targetDir, "--json")
	reShowBytes, _ := outputOwned(reShowCmd, cfg.Logger)
	var reShowOut orcaWorktreeShowOutput
	if err := json.Unmarshal(reShowBytes, &reShowOut); err == nil && reShowOut.OK {
		selector := extractOrcaWorktreeSelector(reShowOut, targetDir)

		setupID := addOut.Result.Repo.ID
		if setupID == "" {
			setupID = reShowOut.Result.Worktree.RepoID
		}
		if setupID == "" && strings.Contains(reShowOut.Result.Worktree.ID, "::") {
			setupID = strings.SplitN(reShowOut.Result.Worktree.ID, "::", 2)[0]
		}
		if setupID == "" {
			listCmd := cfg.commandAt(execPath).exec(ctx, "repo", "list", "--json")
			if listBytes, _ := outputOwned(listCmd, cfg.Logger); len(listBytes) > 0 {
				var listOut orcaRepoListOutput
				if err := json.Unmarshal(listBytes, &listOut); err == nil && listOut.OK {
					for _, r := range listOut.Result.Repos {
						if filepath.Clean(r.Path) == targetDir {
							setupID = r.ID
							break
						}
					}
				}
			}
		}

		lease := &orcaDynamicLease{
			setupID:   setupID,
			selector:  selector,
			targetDir: targetDir,
			paths:     map[string]bool{cleanCwd: true, targetDir: true},
			refCount:  1,
		}
		orcaDynamicLeases[targetDir] = lease
		if cleanCwd != targetDir {
			orcaDynamicLeases[cleanCwd] = lease
		}

		return selector, createLeaseRelease(lease, execPath, cfg), nil
	}

	if reShowOut.Error != nil && reShowOut.Error.Code != "" {
		return "", nil, fmt.Errorf("orca worktree selector failed for %q (%s): %s", cleanCwd, reShowOut.Error.Code, reShowOut.Error.Message)
	}
	return "", nil, fmt.Errorf("orca worktree selector failed for %q: selector_not_found", cleanCwd)
}

func buildOrcaLaunchArgs(prompt string, opts ExecOptions, worktreeSelector ...string) []string {
	agentName := "pi"
	if opts.Model == "claude" || opts.Model == "codex" || opts.Model == "pi" || opts.Model == "antigravity" {
		agentName = opts.Model
	}
	args := []string{"agent", "launch", "--agent", agentName, "--prompt", prompt}
	var selector string
	if len(worktreeSelector) > 0 && worktreeSelector[0] != "" {
		selector = worktreeSelector[0]
	} else if opts.Cwd != "" {
		selector = "path:" + filepath.Clean(opts.Cwd)
	}
	if selector != "" {
		args = append(args, "--worktree", selector)
	}
	if opts.Model != "" && opts.Model != agentName {
		args = append(args, "--model", opts.Model)
	}
	args = append(args, "--json")
	return args
}

type orcaLaunchOutput struct {
	ID     string `json:"id"`
	OK     bool   `json:"ok"`
	Result struct {
		Outcome struct {
			Kind      string `json:"kind"`
			SessionID string `json:"sessionId"`
			Handle    string `json:"handle"`
		} `json:"outcome"`
		WorktreeID string `json:"worktreeId"`
	} `json:"result"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type orcaReadOutput struct {
	ID     string `json:"id"`
	OK     bool   `json:"ok"`
	Result struct {
		OrcaSessionID string `json:"orcaSessionId"`
		State         string `json:"state"`
		Entries       []struct {
			Kind string `json:"kind"`
			Role string `json:"role"`
			Text string `json:"text"`
		} `json:"entries"`
	} `json:"result"`
}

func (b *orcaBackend) Execute(ctx context.Context, prompt string, opts ExecOptions) (*Session, error) {
	execPath, err := resolveOrcaExecutablePath(b.cfg)
	if err != nil {
		return nil, err
	}

	timeout := opts.Timeout
	runCtx, cancel := runContext(ctx, timeout)

	var worktreeSelector string
	var worktreeCleanup func()
	if opts.Cwd != "" {
		selector, cleanup, selErr := resolveOrcaWorktreeSelector(runCtx, execPath, opts.Cwd, b.cfg)
		if selErr != nil {
			cancel()
			return nil, selErr
		}
		worktreeSelector = selector
		worktreeCleanup = cleanup
	}

	launchArgs := buildOrcaLaunchArgs(prompt, opts, worktreeSelector)
	cmd := b.cfg.commandAt(execPath).exec(runCtx, launchArgs...)
	hideAgentWindow(cmd)
	b.cfg.logAgentCommand(cmd, newAgentCommandLogArgs(launchArgs))
	cmd.WaitDelay = 10 * time.Second
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}
	cmd.Env = buildEnv(b.cfg.Env)

	sess := newWorkerSession(cmd, opts.Supervision)
	stdout, err := sess.StdoutPipe()
	if err != nil {
		cancel()
		if worktreeCleanup != nil {
			worktreeCleanup()
		}
		return nil, fmt.Errorf("orca stdout pipe: %w", err)
	}

	stderrBuf := newStderrTail(newLogWriter(b.cfg.Logger, "[orca:stderr] "), agentStderrTailBytes)
	cmd.Stderr = stderrBuf

	if err := sess.Start(runCtx, b.cfg.Logger); err != nil {
		cancel()
		if worktreeCleanup != nil {
			worktreeCleanup()
		}
		return nil, fmt.Errorf("start orca agent launch: %w", err)
	}

	msgCh := make(chan Message, 256)
	resCh := make(chan Result, 1)

	go func() {
		defer cancel()
		defer close(msgCh)
		defer close(resCh)
		if worktreeCleanup != nil {
			defer worktreeCleanup()
		}

		finish := func(r Result) {
			if worktreeCleanup != nil {
				worktreeCleanup()
			}
			resCh <- r
		}

		startTime := time.Now()
		var launchOut orcaLaunchOutput
		decErr := json.NewDecoder(stdout).Decode(&launchOut)
		waitErr := sess.Wait(runCtx)

		if decErr != nil {
			errText := string(stderrBuf.Tail())
			if errText == "" {
				errText = fmt.Sprintf("decode launch json: %v", decErr)
			}
			finish(Result{
				Status:     "failed",
				Error:      errText,
				DurationMs: time.Since(startTime).Milliseconds(),
			})
			return
		}

		if !launchOut.OK || launchOut.Error != nil {
			msg := "orca launch failed"
			if launchOut.Error != nil {
				msg = fmt.Sprintf("orca launch failed (%s): %s", launchOut.Error.Code, launchOut.Error.Message)
			} else if waitErr != nil {
				msg = fmt.Sprintf("orca launch failed: %v", waitErr)
			}
			finish(Result{
				Status:     "failed",
				Error:      msg,
				DurationMs: time.Since(startTime).Milliseconds(),
			})
			return
		}

		sessionID := launchOut.Result.Outcome.SessionID
		if sessionID != "" {
			trySend(msgCh, Message{
				Type:      MessageStatus,
				Status:    "running",
				SessionID: sessionID,
			})
		}

		// Read output using orca agent read
		var finalOutput string
		var terminalState string
		readInterval := 500 * time.Millisecond
		maxPolls := 240 // up to 120s
		if timeout > 0 {
			calcPolls := int(timeout / readInterval)
			if calcPolls > maxPolls {
				maxPolls = calcPolls
			}
		}

		for i := 0; i < maxPolls; i++ {
			select {
			case <-runCtx.Done():
				finish(Result{
					Status:     "cancelled",
					SessionID:  sessionID,
					Output:     finalOutput,
					DurationMs: time.Since(startTime).Milliseconds(),
				})
				return
			case <-time.After(readInterval):
			}

			readCmd := b.cfg.commandAt(execPath).exec(runCtx, "agent", "read", "orca_session_id:"+sessionID, "--json")
			readBytes, err := outputOwned(readCmd, b.cfg.Logger)
			if err != nil {
				continue
			}

			var readOut orcaReadOutput
			if err := json.Unmarshal(readBytes, &readOut); err != nil || !readOut.OK {
				continue
			}

			var assistantText string
			for _, entry := range readOut.Result.Entries {
				if entry.Role == "assistant" && entry.Text != "" {
					assistantText = entry.Text
				}
			}

			if assistantText != "" && assistantText != finalOutput {
				finalOutput = assistantText
				trySend(msgCh, Message{
					Type:    MessageText,
					Content: finalOutput,
				})
			}

			if readOut.Result.State == "done" || readOut.Result.State == "completed" || readOut.Result.State == "settled" {
				terminalState = "done"
				break
			}
			if readOut.Result.State == "failed" || readOut.Result.State == "error" {
				terminalState = "failed"
				break
			}
			if readOut.Result.State == "cancelled" {
				terminalState = "cancelled"
				break
			}
		}

		if terminalState == "done" {
			finish(Result{
				Status:     "completed",
				Output:     finalOutput,
				SessionID:  sessionID,
				DurationMs: time.Since(startTime).Milliseconds(),
			})
			return
		}

		if terminalState == "cancelled" {
			finish(Result{
				Status:     "cancelled",
				Output:     finalOutput,
				SessionID:  sessionID,
				DurationMs: time.Since(startTime).Milliseconds(),
			})
			return
		}

		if terminalState == "failed" {
			errMsg := "orca agent session failed"
			if finalOutput != "" {
				errMsg = finalOutput
			}
			finish(Result{
				Status:     "failed",
				Output:     finalOutput,
				Error:      errMsg,
				SessionID:  sessionID,
				DurationMs: time.Since(startTime).Milliseconds(),
			})
			return
		}

		finish(Result{
			Status:     "timeout",
			Output:     finalOutput,
			Error:      "orca agent session did not reach terminal state within timeout",
			SessionID:  sessionID,
			DurationMs: time.Since(startTime).Milliseconds(),
		})
	}()

	return &Session{
		Messages: msgCh,
		Result:   resCh,
	}, nil
}
