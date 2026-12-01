package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// orcaBackend implements Backend by leveraging the Stably Orca CLI (v1.4.280)
// orchestration lifecycle: starting a supervised worker with `--keep-open` on cold start,
// sending follow-up prompts to the live worker dispatch via `orchestration send --to dispatch:<id>`
// on warm resume, and reading bounded incremental/terminal output via `orchestration worker-read`.
//
// Continuous session reuse keeps the worker process alive and context retained across
// multiple turns on the same issue/agent, avoiding repeated cold-start startup overhead.
// If a prior dispatch is no longer live, orcaBackend reports Result.ResumeRejected = true,
// enabling Multica daemon to transparently fall back to a fresh session.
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

type orcaActiveSession struct {
	dispatchID string
	targetDir  string
	selector   string
	cleanup    func()
	createdAt  time.Time
	busy       bool
}

var (
	orcaWorktreeMu         sync.Mutex
	orcaPreRegisteredCache = make(map[string]string)
	orcaDynamicLeases      = make(map[string]*orcaDynamicLease)

	orcaCoordMu        sync.Mutex
	orcaCoordTerminals = make(map[string]string) // worktreeSelector -> coordHandle

	orcaSessionMu      sync.Mutex
	orcaActiveSessions = make(map[string]*orcaActiveSession) // dispatchID -> session info
)

func resetOrcaWorktreeStateForTest() {
	orcaWorktreeMu.Lock()
	orcaPreRegisteredCache = make(map[string]string)
	orcaDynamicLeases = make(map[string]*orcaDynamicLease)
	orcaWorktreeMu.Unlock()

	orcaCoordMu.Lock()
	orcaCoordTerminals = make(map[string]string)
	orcaCoordMu.Unlock()

	orcaSessionMu.Lock()
	orcaActiveSessions = make(map[string]*orcaActiveSession)
	orcaSessionMu.Unlock()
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

			// Close coordinator terminal if one was created for this dynamic selector
			orcaCoordMu.Lock()
			if coordHandle, ok := orcaCoordTerminals[lease.selector]; ok {
				delete(orcaCoordTerminals, lease.selector)
				cleanCtx, cancelClean := context.WithTimeout(context.Background(), 5*time.Second)
				closeCmd := cfg.commandAt(execPath).exec(cleanCtx, "terminal", "close", "--terminal", coordHandle, "--tab", "--json")
				closeCmd.Env = buildOrcaEnv(cfg.Env)
				_, _ = outputOwned(closeCmd, cfg.Logger)
				cancelClean()
			}
			orcaCoordMu.Unlock()

			if lease.setupID != "" {
				cleanCtx, cancelClean := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancelClean()
				delCmd := cfg.commandAt(execPath).exec(cleanCtx, "project", "setup-delete", "--setup", lease.setupID, "--force", "--json")
				_, _ = outputOwned(delCmd, cfg.Logger)
			}
		})
	}
}

// ensureCoordinatorTerminal retrieves or creates a coordinator terminal for the given worktree selector.
func ensureCoordinatorTerminal(ctx context.Context, execPath, worktreeSelector string, cfg Config) (string, error) {
	if worktreeSelector == "" {
		return "", nil
	}

	orcaCoordMu.Lock()
	defer orcaCoordMu.Unlock()

	if handle, ok := orcaCoordTerminals[worktreeSelector]; ok && handle != "" {
		showCmd := cfg.commandAt(execPath).exec(ctx, "terminal", "show", "--terminal", handle, "--json")
		showCmd.Env = buildOrcaEnv(cfg.Env)
		showBytes, err := outputOwned(showCmd, cfg.Logger)
		if err == nil {
			var showOut struct {
				OK bool `json:"ok"`
			}
			if json.Unmarshal(showBytes, &showOut) == nil && showOut.OK {
				return handle, nil
			}
		}
	}

	createCmd := cfg.commandAt(execPath).exec(ctx, "terminal", "create", "--worktree", worktreeSelector, "--title", "multica-coordinator", "--json")
	createCmd.Env = buildOrcaEnv(cfg.Env)
	createBytes, err := outputOwned(createCmd, cfg.Logger)
	if err != nil {
		return "", fmt.Errorf("orca terminal create failed: %w", err)
	}
	var createOut struct {
		OK     bool `json:"ok"`
		Result struct {
			Handle   string `json:"handle"`
			Terminal struct {
				Handle string `json:"handle"`
			} `json:"terminal"`
		} `json:"result"`
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(createBytes, &createOut); err != nil {
		return "", fmt.Errorf("decode terminal create output: %w", err)
	}
	handle := createOut.Result.Handle
	if handle == "" {
		handle = createOut.Result.Terminal.Handle
	}
	if !createOut.OK || handle == "" {
		msg := "terminal create failed"
		if createOut.Error != nil {
			msg = fmt.Sprintf("terminal create failed (%s): %s", createOut.Error.Code, createOut.Error.Message)
		}
		return "", fmt.Errorf("%s", msg)
	}
	orcaCoordTerminals[worktreeSelector] = handle
	return handle, nil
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

// buildOrcaEnv strips any outer Orca agent session variables from the environment
// to ensure Multica operates as an independent orchestrator and is never fenced by an outer session.
func buildOrcaEnv(extra map[string]string) []string {
	env := os.Environ()
	filtered := make([]string, 0, len(env))
	for _, e := range env {
		if strings.HasPrefix(e, "ORCA_AGENT_SESSION_ID=") ||
			strings.HasPrefix(e, "ORCA_STRUCTURED_SESSION=") ||
			strings.HasPrefix(e, "ORCA_AGENT_SESSION_SPAWN_TOKEN=") ||
			strings.HasPrefix(e, "ORCA_PI_BACKGROUND_WORK_DIR=") {
			continue
		}
		filtered = append(filtered, e)
	}
	return mergeEnv(filtered, extra)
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

// buildOrcaWorkerStartArgs constructs the argument slice for `orca orchestration worker-start --keep-open`.
func buildOrcaWorkerStartArgs(specFilePath string, opts ExecOptions, coordHandle string, worktreeSelector ...string) []string {
	agentName := "pi"
	if opts.Model == "claude" || opts.Model == "codex" || opts.Model == "pi" || opts.Model == "antigravity" {
		agentName = opts.Model
	}
	args := []string{"orchestration", "worker-start", "--environment", "local", "--spec-file", specFilePath}
	var selector string
	if len(worktreeSelector) > 0 && worktreeSelector[0] != "" {
		selector = worktreeSelector[0]
	} else if opts.Cwd != "" {
		selector = "path:" + filepath.Clean(opts.Cwd)
	}
	if selector != "" {
		args = append(args, "--worktree", selector)
	}
	args = append(args, "--agent", agentName)
	if coordHandle != "" {
		args = append(args, "--from", coordHandle)
	}
	args = append(args, "--keep-open")
	if opts.Model != "" && opts.Model != agentName {
		args = append(args, "--model", opts.Model)
	}
	if opts.ThinkingLevel != "" {
		args = append(args, "--effort", opts.ThinkingLevel)
	}
	args = append(args, "--json")
	return args
}

// buildOrcaSendArgs constructs the argument slice for `orca orchestration send --to dispatch:<id>`.
func buildOrcaSendArgs(bodyFilePath string, toDispatchID string, coordHandle string) []string {
	args := []string{"orchestration", "send", "--environment", "local"}
	if coordHandle != "" {
		args = append(args, "--from", coordHandle)
	}
	args = append(args, "--to", "dispatch:"+toDispatchID, "--subject", "multica-task", "--body-file", bodyFilePath, "--json")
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

type orcaWorkerStartOutput struct {
	ID     string `json:"id"`
	OK     bool   `json:"ok"`
	Result struct {
		DispatchID string `json:"dispatchId"`
		TaskID     string `json:"taskId"`
		Terminal   string `json:"terminal"`
		KeptOpen   bool   `json:"keptOpen"`
	} `json:"result"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type orcaSendOutput struct {
	ID     string `json:"id"`
	OK     bool   `json:"ok"`
	Result struct {
		Delivery   string `json:"delivery"`
		FollowUpOf string `json:"followUpOf"`
		DispatchID string `json:"dispatchId"`
		TaskID     string `json:"taskId"`
		Terminal   string `json:"terminal"`
	} `json:"result"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type orcaWorkerShowOutput struct {
	ID     string `json:"id"`
	OK     bool   `json:"ok"`
	Result struct {
		DispatchID    string `json:"dispatchId"`
		TaskID        string `json:"taskId"`
		RunID         string `json:"runId"`
		FollowUpOf    string `json:"followUpOf"`
		HandedOnTo    string `json:"handedOnTo"`
		State         string `json:"state"`
		Stage         string `json:"stage"`
		Liveness      string `json:"liveness"`
		Terminal      string `json:"terminal"`
		TerminalState string `json:"terminalState"`
		Dispatch      struct {
			ID            string `json:"id"`
			State         string `json:"state"`
			Stage         string `json:"stage"`
			Liveness      string `json:"liveness"`
			TerminalState string `json:"terminalState"`
		} `json:"dispatch"`
	} `json:"result"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type orcaWorkerReadOutput struct {
	ID     string `json:"id"`
	OK     bool   `json:"ok"`
	Result struct {
		DispatchID string `json:"dispatchId"`
		Source     string `json:"source"`
		Transcript struct {
			Messages []struct {
				Role   string `json:"role"`
				Blocks []struct {
					Type    string         `json:"type"`
					Text    string         `json:"text"`
					Name    string         `json:"name"`
					CallID  string         `json:"callId"`
					Input   map[string]any `json:"input"`
					Output  string         `json:"output"`
					IsError bool           `json:"isError"`
				} `json:"blocks"`
			} `json:"messages"`
		} `json:"transcript"`
		Status struct {
			Worker   string `json:"worker"`
			Terminal string `json:"terminal"`
			Liveness string `json:"liveness"`
		} `json:"status"`
		Projection struct {
			DispatchID string `json:"dispatchId"`
			Outcome    string `json:"outcome"`
			Stage      struct {
				Worker   string `json:"worker"`
				Dispatch string `json:"dispatch"`
				Detail   string `json:"detail"`
				Activity string `json:"activity"`
			} `json:"stage"`
			Resource struct {
				TerminalState string `json:"terminalState"`
			} `json:"resource"`
		} `json:"projection"`
		OrcaSessionID string `json:"orcaSessionId"`
		State         string `json:"state"`
		Entries       []struct {
			Kind string `json:"kind"`
			Role string `json:"role"`
			Text string `json:"text"`
		} `json:"entries"`
	} `json:"result"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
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

	coordHandle, coordErr := ensureCoordinatorTerminal(runCtx, execPath, worktreeSelector, b.cfg)
	if coordErr != nil {
		cancel()
		if worktreeCleanup != nil {
			worktreeCleanup()
		}
		return nil, fmt.Errorf("ensure orca coordinator terminal: %w", coordErr)
	}

	msgCh := make(chan Message, 256)
	resCh := make(chan Result, 1)

	go func() {
		defer cancel()
		defer close(msgCh)
		defer close(resCh)

		startTime := time.Now()
		var activeDispatchID string

		var finishOnce sync.Once
		finish := func(r Result) {
			finishOnce.Do(func() {
				orcaSessionMu.Lock()
				if opts.ResumeSessionID != "" {
					if oldSess, ok := orcaActiveSessions[opts.ResumeSessionID]; ok {
						oldSess.busy = false
						if r.Status == "completed" && opts.ResumeSessionID != r.SessionID {
							if worktreeCleanup != nil && oldSess.cleanup != nil {
								// Release old session's dynamic lease reference to keep 1:1 balance
								// for the ongoing continuous session.
								oldSess.cleanup()
							} else if worktreeCleanup == nil && oldSess.cleanup != nil {
								worktreeCleanup = oldSess.cleanup
							}
							delete(orcaActiveSessions, opts.ResumeSessionID)
						}
					}
				}

				if r.Status == "completed" && r.SessionID != "" {
					orcaActiveSessions[r.SessionID] = &orcaActiveSession{
						dispatchID: r.SessionID,
						targetDir:  filepath.Clean(opts.Cwd),
						selector:   worktreeSelector,
						cleanup:    worktreeCleanup,
						createdAt:  time.Now(),
						busy:       false,
					}
					orcaSessionMu.Unlock()
				} else {
					if r.SessionID != "" {
						delete(orcaActiveSessions, r.SessionID)
					}
					orcaSessionMu.Unlock()
					if worktreeCleanup != nil {
						worktreeCleanup()
					}
				}
				resCh <- r
			})
		}

		// 1. Warm resume: try orchestration send to live worker dispatch
		if opts.ResumeSessionID != "" {
			orcaSessionMu.Lock()
			oldSess, hasOldSess := orcaActiveSessions[opts.ResumeSessionID]
			if hasOldSess {
				if oldSess.busy {
					orcaSessionMu.Unlock()
					finish(Result{
						Status:         "failed",
						ResumeRejected: true,
						SessionID:      opts.ResumeSessionID,
						Error:          fmt.Sprintf("orca worker session %q is currently busy with another execution", opts.ResumeSessionID),
						DurationMs:     time.Since(startTime).Milliseconds(),
					})
					return
				}
				if opts.Cwd != "" && oldSess.targetDir != "" && oldSess.targetDir != filepath.Clean(opts.Cwd) {
					orcaSessionMu.Unlock()
					finish(Result{
						Status:         "failed",
						ResumeRejected: true,
						SessionID:      opts.ResumeSessionID,
						Error:          fmt.Sprintf("orca worker session %q belongs to %q, cannot resume in %q", opts.ResumeSessionID, oldSess.targetDir, opts.Cwd),
						DurationMs:     time.Since(startTime).Milliseconds(),
					})
					return
				}
				oldSess.busy = true
			}
			orcaSessionMu.Unlock()

			showCmd := b.cfg.commandAt(execPath).exec(runCtx, "orchestration", "worker-show", "--dispatch", opts.ResumeSessionID, "--json")
			showCmd.Env = buildOrcaEnv(b.cfg.Env)
			showBytes, showErr := outputOwned(showCmd, b.cfg.Logger)
			var showOut orcaWorkerShowOutput
			var liveness string
			var termState string
			var handedOnTo string
			var workerState string
			if showErr == nil && json.Unmarshal(showBytes, &showOut) == nil && showOut.OK {
				liveness = strings.ToLower(showOut.Result.Liveness)
				if liveness == "" {
					liveness = strings.ToLower(showOut.Result.Dispatch.Liveness)
				}
				termState = strings.ToLower(showOut.Result.TerminalState)
				if termState == "" {
					termState = strings.ToLower(showOut.Result.Dispatch.TerminalState)
				}
				handedOnTo = showOut.Result.HandedOnTo
				workerState = strings.ToLower(showOut.Result.State)
				if workerState == "" {
					workerState = strings.ToLower(showOut.Result.Dispatch.State)
				}
			}

			if showErr != nil || !showOut.OK ||
				liveness == "dead" || liveness == "exited" ||
				termState == "closed" || termState == "released" ||
				handedOnTo != "" || workerState == "cancelled" {
				finish(Result{
					Status:         "failed",
					ResumeRejected: true,
					SessionID:      opts.ResumeSessionID,
					Error:          fmt.Sprintf("orca worker session %q is not live or cannot be resumed", opts.ResumeSessionID),
					DurationMs:     time.Since(startTime).Milliseconds(),
				})
				return
			}

			bodyFile, err := os.CreateTemp("", "orca-send-body-*.txt")
			if err != nil {
				finish(Result{
					Status:     "failed",
					Error:      fmt.Sprintf("create prompt temp file: %v", err),
					DurationMs: time.Since(startTime).Milliseconds(),
				})
				return
			}
			defer os.Remove(bodyFile.Name())
			if _, err := bodyFile.WriteString(prompt); err != nil {
				_ = bodyFile.Close()
				finish(Result{
					Status:     "failed",
					Error:      fmt.Sprintf("write prompt temp file: %v", err),
					DurationMs: time.Since(startTime).Milliseconds(),
				})
				return
			}
			_ = bodyFile.Close()

			sendArgs := buildOrcaSendArgs(bodyFile.Name(), opts.ResumeSessionID, coordHandle)
			sendCmd := b.cfg.commandAt(execPath).exec(runCtx, sendArgs...)
			hideAgentWindow(sendCmd)
			b.cfg.logAgentCommand(sendCmd, newAgentCommandLogArgs(sendArgs))
			if opts.Cwd != "" {
				sendCmd.Dir = opts.Cwd
			}
			sendCmd.Env = buildOrcaEnv(b.cfg.Env)

			sendBytes, sendErr := outputOwned(sendCmd, b.cfg.Logger)
			var sendOut orcaSendOutput
			if sendErr != nil || json.Unmarshal(sendBytes, &sendOut) != nil || !sendOut.OK || sendOut.Result.DispatchID == "" {
				errMsg := "orca orchestration send failed"
				if sendOut.Error != nil {
					errMsg = fmt.Sprintf("orca orchestration send failed (%s): %s", sendOut.Error.Code, sendOut.Error.Message)
				} else if sendErr != nil {
					errMsg = fmt.Sprintf("orca orchestration send failed: %v", sendErr)
				}
				finish(Result{
					Status:         "failed",
					ResumeRejected: true,
					SessionID:      opts.ResumeSessionID,
					Error:          errMsg,
					DurationMs:     time.Since(startTime).Milliseconds(),
				})
				return
			}
			activeDispatchID = sendOut.Result.DispatchID
		} else {
			// 2. Cold start: worker-start --keep-open
			specFile, err := os.CreateTemp("", "orca-spec-*.txt")
			if err != nil {
				finish(Result{
					Status:     "failed",
					Error:      fmt.Sprintf("create spec temp file: %v", err),
					DurationMs: time.Since(startTime).Milliseconds(),
				})
				return
			}
			defer os.Remove(specFile.Name())
			if _, err := specFile.WriteString(prompt); err != nil {
				_ = specFile.Close()
				finish(Result{
					Status:     "failed",
					Error:      fmt.Sprintf("write spec temp file: %v", err),
					DurationMs: time.Since(startTime).Milliseconds(),
				})
				return
			}
			_ = specFile.Close()

			startArgs := buildOrcaWorkerStartArgs(specFile.Name(), opts, coordHandle, worktreeSelector)
			startCmd := b.cfg.commandAt(execPath).exec(runCtx, startArgs...)
			hideAgentWindow(startCmd)
			b.cfg.logAgentCommand(startCmd, newAgentCommandLogArgs(startArgs))
			if opts.Cwd != "" {
				startCmd.Dir = opts.Cwd
			}
			startCmd.Env = buildOrcaEnv(b.cfg.Env)

			startBytes, startErr := outputOwned(startCmd, b.cfg.Logger)
			var startOut orcaWorkerStartOutput
			if startErr != nil || json.Unmarshal(startBytes, &startOut) != nil || !startOut.OK || startOut.Result.DispatchID == "" {
				errMsg := "orca orchestration worker-start failed"
				if startOut.Error != nil {
					errMsg = fmt.Sprintf("orca worker-start failed (%s): %s", startOut.Error.Code, startOut.Error.Message)
				} else if startErr != nil {
					errMsg = fmt.Sprintf("orca worker-start failed: %v", startErr)
				}
				finish(Result{
					Status:     "failed",
					Error:      errMsg,
					DurationMs: time.Since(startTime).Milliseconds(),
				})
				return
			}
			activeDispatchID = startOut.Result.DispatchID
		}

		if activeDispatchID != "" {
			trySend(msgCh, Message{
				Type:      MessageStatus,
				Status:    "running",
				SessionID: activeDispatchID,
			})
		}

		// 3. Poll worker-read output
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

		lastSeenBlocks := 0

		for i := 0; i < maxPolls; i++ {
			select {
			case <-runCtx.Done():
				stopCmd := b.cfg.commandAt(execPath).exec(context.Background(), "orchestration", "worker-stop", "--dispatch", activeDispatchID, "--json")
				stopCmd.Env = buildOrcaEnv(b.cfg.Env)
				_, _ = outputOwned(stopCmd, b.cfg.Logger)
				relCmd := b.cfg.commandAt(execPath).exec(context.Background(), "orchestration", "worker-release", "--dispatch", activeDispatchID, "--json")
				relCmd.Env = buildOrcaEnv(b.cfg.Env)
				_, _ = outputOwned(relCmd, b.cfg.Logger)

				status := "cancelled"
				errMsg := ""
				if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
					status = "timeout"
					errMsg = "orca worker session timed out"
				}

				finish(Result{
					Status:     status,
					Error:      errMsg,
					SessionID:  activeDispatchID,
					Output:     finalOutput,
					DurationMs: time.Since(startTime).Milliseconds(),
				})
				return
			case <-time.After(readInterval):
			}

			readCmd := b.cfg.commandAt(execPath).exec(runCtx, "orchestration", "worker-read", "--dispatch", activeDispatchID, "--json")
			readCmd.Env = buildOrcaEnv(b.cfg.Env)
			readBytes, err := outputOwned(readCmd, b.cfg.Logger)
			if err != nil {
				continue
			}

			var readOut orcaWorkerReadOutput
			if err := json.Unmarshal(readBytes, &readOut); err != nil || !readOut.OK {
				continue
			}

			currentBlocks := 0
			var currentAssistantTexts []string
			for _, msg := range readOut.Result.Transcript.Messages {
				if msg.Role == "assistant" {
					for _, blk := range msg.Blocks {
						currentBlocks++
						if currentBlocks > lastSeenBlocks {
							if blk.Type == "text" && blk.Text != "" {
								trySend(msgCh, Message{
									Type:    MessageText,
									Content: blk.Text,
								})
							} else if blk.Type == "tool-call" {
								trySend(msgCh, Message{
									Type:   MessageToolUse,
									Tool:   blk.Name,
									CallID: blk.CallID,
									Input:  blk.Input,
								})
							} else if blk.Type == "tool-result" {
								isErr := blk.IsError
								trySend(msgCh, Message{
									Type:    MessageToolResult,
									Output:  blk.Output,
									CallID:  blk.CallID,
									IsError: &isErr,
								})
							}
						}
						if blk.Type == "text" && blk.Text != "" {
							currentAssistantTexts = append(currentAssistantTexts, blk.Text)
						} else if blk.Type == "tool-result" && blk.Output != "" {
							currentAssistantTexts = append(currentAssistantTexts, blk.Output)
						}
					}
				}
			}
			lastSeenBlocks = currentBlocks
			if len(currentAssistantTexts) > 0 {
				finalOutput = strings.Join(currentAssistantTexts, "\n\n")
			}

			if len(readOut.Result.Transcript.Messages) == 0 && len(readOut.Result.Entries) > 0 {
				for _, entry := range readOut.Result.Entries {
					if entry.Role == "assistant" && entry.Text != "" {
						if entry.Text != finalOutput {
							finalOutput = entry.Text
							trySend(msgCh, Message{
								Type:    MessageText,
								Content: finalOutput,
							})
						}
					}
				}
			}

			outcome := strings.ToLower(readOut.Result.Projection.Outcome)
			workerStatus := strings.ToLower(readOut.Result.Status.Worker)
			stageDetail := strings.ToLower(readOut.Result.Projection.Stage.Detail)
			stageDispatch := strings.ToLower(readOut.Result.Projection.Stage.Dispatch)
			state := strings.ToLower(readOut.Result.State)

			if outcome == "succeeded" || workerStatus == "succeeded" || stageDispatch == "completed" || stageDetail == "settled" || state == "done" || state == "completed" || state == "settled" {
				terminalState = "done"
				break
			}
			if outcome == "failed" || workerStatus == "failed" || stageDispatch == "failed" || state == "failed" || state == "error" {
				terminalState = "failed"
				break
			}
			if outcome == "cancelled" || workerStatus == "cancelled" || state == "cancelled" {
				terminalState = "cancelled"
				break
			}
		}

		if terminalState == "done" {
			finish(Result{
				Status:     "completed",
				Output:     finalOutput,
				SessionID:  activeDispatchID,
				DurationMs: time.Since(startTime).Milliseconds(),
			})
			return
		}

		if terminalState == "cancelled" {
			finish(Result{
				Status:     "cancelled",
				Output:     finalOutput,
				SessionID:  activeDispatchID,
				DurationMs: time.Since(startTime).Milliseconds(),
			})
			return
		}

		if terminalState == "failed" {
			errMsg := "orca agent worker failed"
			if finalOutput != "" {
				errMsg = finalOutput
			}
			finish(Result{
				Status:     "failed",
				Output:     finalOutput,
				Error:      errMsg,
				SessionID:  activeDispatchID,
				DurationMs: time.Since(startTime).Milliseconds(),
			})
			return
		}

		stopCmd := b.cfg.commandAt(execPath).exec(context.Background(), "orchestration", "worker-stop", "--dispatch", activeDispatchID, "--json")
		stopCmd.Env = buildOrcaEnv(b.cfg.Env)
		_, _ = outputOwned(stopCmd, b.cfg.Logger)
		relCmd := b.cfg.commandAt(execPath).exec(context.Background(), "orchestration", "worker-release", "--dispatch", activeDispatchID, "--json")
		relCmd.Env = buildOrcaEnv(b.cfg.Env)
		_, _ = outputOwned(relCmd, b.cfg.Logger)

		finish(Result{
			Status:     "timeout",
			Output:     finalOutput,
			Error:      "orca worker session did not reach terminal state within timeout",
			SessionID:  activeDispatchID,
			DurationMs: time.Since(startTime).Milliseconds(),
		})
	}()

	return &Session{
		Messages: msgCh,
		Result:   resCh,
	}, nil
}

// StopSession stops and releases an active Orca worker session, releasing its dynamic worktree lease if held.
func (b *orcaBackend) StopSession(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return nil
	}
	execPath, err := resolveOrcaExecutablePath(b.cfg)
	if err != nil {
		return err
	}

	stopCmd := b.cfg.commandAt(execPath).exec(ctx, "orchestration", "worker-stop", "--dispatch", sessionID, "--json")
	stopCmd.Env = buildOrcaEnv(b.cfg.Env)
	_, _ = outputOwned(stopCmd, b.cfg.Logger)

	relCmd := b.cfg.commandAt(execPath).exec(ctx, "orchestration", "worker-release", "--dispatch", sessionID, "--json")
	relCmd.Env = buildOrcaEnv(b.cfg.Env)
	_, _ = outputOwned(relCmd, b.cfg.Logger)

	orcaSessionMu.Lock()
	sess, ok := orcaActiveSessions[sessionID]
	if ok {
		delete(orcaActiveSessions, sessionID)
	}
	orcaSessionMu.Unlock()

	if ok && sess.cleanup != nil {
		sess.cleanup()
	}
	return nil
}
