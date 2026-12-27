package auth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/filelock"
	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
)

type LoginConfig struct {
	PythonBin        string
	HelperDir        string
	StorageStatePath string
	Headless         bool
	QROutputPath     string
	// Phone switches the helper to phone-number login (Toss app approval
	// push). Its fields reach the helper only through the environment.
	Phone *PhoneLogin
}

// PhoneLogin is the identity the Toss sign-in form asks for. Never persisted
// or logged: it is handed to the helper process and dropped.
type PhoneLogin struct {
	Name   string
	Birth  string // YYMMDD
	Number string // 010XXXXXXXX
}

type Options struct {
	LoginConfig     LoginConfig
	Runner          LoginRunner
	Validator       SessionValidator
	ExtensionRunner ExtensionRunner
	PollInterval    time.Duration // defaults to 1s when zero
}

type Service struct {
	store           session.Store
	sessionFile     string
	loginConfig     LoginConfig
	runner          LoginRunner
	validator       SessionValidator
	extensionRunner ExtensionRunner
	pollInterval    time.Duration
}

type Status struct {
	Active          bool       `json:"active"`
	Expired         bool       `json:"expired"`
	Provider        string     `json:"provider,omitempty"`
	CookieCount     int        `json:"cookie_count,omitempty"`
	StorageKeys     int        `json:"storage_keys,omitempty"`
	RetrievedAt     *time.Time `json:"retrieved_at,omitempty"`
	ExpiresAt       *time.Time `json:"expires_at,omitempty"`
	ServerExpiresAt *time.Time `json:"server_expires_at,omitempty"`
	SessionFile     string     `json:"session_file"`
	Validated       bool       `json:"validated"`
	Valid           bool       `json:"valid"`
	ValidationError string     `json:"validation_error,omitempty"`
	CheckedAt       *time.Time `json:"checked_at,omitempty"`
}

type SessionValidator interface {
	ValidateSession(context.Context) error
	GetServerExpiredAt(context.Context) (time.Time, error)
}

type ExtensionRunner interface {
	RequestExtension(context.Context) (string, error)
	GetExtensionStatus(context.Context, string) (client.ExtensionStatus, error)
	FinalizeExtension(context.Context, string) error
	GetServerExpiredAt(context.Context) (time.Time, error)
}

func DefaultLoginConfig(cacheDir string) LoginConfig {
	pythonBin := os.Getenv("TOSSCTL_AUTH_HELPER_PYTHON")
	if pythonBin == "" {
		pythonBin = resolveDefaultPythonBin()
	}

	helperDir := os.Getenv("TOSSCTL_AUTH_HELPER_DIR")
	// An explicit TOSSCTL_AUTH_HELPER_DIR is honored as-is (even relative):
	// the user asked for that directory. The default resolution never yields
	// a CWD-relative path (see resolveDefaultHelperDir).
	if helperDir == "" {
		helperDir = resolveDefaultHelperDir()
	}

	storageStatePath := os.Getenv("TOSSCTL_AUTH_STORAGE_STATE")
	if storageStatePath == "" {
		storageStatePath = filepath.Join(cacheDir, "auth", "playwright-storage-state.json")
	}

	return LoginConfig{
		PythonBin:        pythonBin,
		HelperDir:        helperDir,
		StorageStatePath: storageStatePath,
	}
}

func resolveDefaultPythonBin() string {
	for _, candidate := range defaultPythonCandidates() {
		if candidate == "" {
			continue
		}
		if _, err := exec.LookPath(candidate); err == nil {
			return candidate
		}
	}
	if runtime.GOOS == "windows" {
		return "python"
	}
	return "python3"
}

func defaultPythonCandidates() []string {
	var candidates []string
	for _, toolDir := range uvToolDirs() {
		for _, tool := range uvToolNames {
			candidates = append(candidates,
				filepath.Join(toolDir, tool, "bin", "python"),
				filepath.Join(toolDir, tool, "bin", "python3"),
				filepath.Join(toolDir, tool, "Scripts", "python.exe"),
			)
		}
	}
	if runtime.GOOS == "windows" {
		// `py` (the Windows Python launcher) is frequently present even when
		// `python` is missing from PATH; install.ps1 falls back to it too.
		return append(candidates, "python", "python.exe", "python3", "py")
	}
	return append(candidates, "python3")
}

// `playwright` works as a candidate even though it lacks the helper module —
// `python -m tossctl_auth_helper` resolves from cfg.HelperDir (cmd.Dir).
var uvToolNames = []string{"tossctl-auth-helper", "playwright"}

func uvToolDirs() []string {
	var dirs []string

	if dir := os.Getenv("UV_TOOL_DIR"); dir != "" {
		dirs = append(dirs, dir)
	}

	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		dirs = append(dirs, filepath.Join(xdg, "uv", "tools"))
	}

	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".local", "share", "uv", "tools"))
	}

	if appdata := os.Getenv("APPDATA"); appdata != "" {
		dirs = append(dirs, filepath.Join(appdata, "uv", "tools"))
	}

	return dirs
}

// exeDirs 는 헬퍼를 찾을 기준 디렉터리들. os.Executable 은 심링크를 풀지 않으므로
// (brew 링크 → 실제 설치 경로) 해석본도 함께 본다.
func exeDirs() []string {
	exePath, err := os.Executable()
	if err != nil {
		return nil
	}

	dirs := []string{filepath.Dir(exePath)}
	if real, err := filepath.EvalSymlinks(exePath); err == nil {
		if realDir := filepath.Dir(real); realDir != dirs[0] {
			dirs = append(dirs, realDir)
		}
	}
	return dirs
}

// resolveDefaultHelperDir picks the auth-helper directory when
// TOSSCTL_AUTH_HELPER_DIR is unset. Every candidate is anchored at the
// running binary — never at the current working directory: a bare
// "auth-helper" CWD candidate would let any directory the user (or their
// agent) happens to cd into supply the code that handles login cookies.
// Developers running from a source checkout export TOSSCTL_AUTH_HELPER_DIR
// explicitly instead.
func resolveDefaultHelperDir() string {
	var candidates []string

	for _, exeDir := range exeDirs() {
		candidates = append(candidates,
			filepath.Join(exeDir, "auth-helper"),
			// 개발 레이아웃: repo/bin/tossctl 과 repo/auth-helper 가 형제
			filepath.Join(exeDir, "..", "auth-helper"),
			filepath.Join(exeDir, "..", "libexec", "auth-helper"),
			filepath.Join(exeDir, "..", "share", "tossctl", "auth-helper"),
		)
	}

	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
	}

	if len(candidates) > 0 {
		return candidates[0]
	}
	// os.Executable failed: no anchor to resolve against. Refuse with an
	// empty dir (the runner errors clearly) rather than falling back to a
	// CWD-relative path.
	return ""
}

func NewService(store session.Store, sessionFile string, opts Options) *Service {
	runner := opts.Runner
	if runner == nil {
		runner = PythonLoginRunner{}
	}

	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = time.Second
	}

	return &Service{
		store:           store,
		sessionFile:     sessionFile,
		loginConfig:     opts.LoginConfig,
		runner:          runner,
		validator:       opts.Validator,
		extensionRunner: opts.ExtensionRunner,
		pollInterval:    pollInterval,
	}
}

// sessionLockWait bounds how long a session write waits for another process.
// Holders only read and rewrite a small file, so a longer wait means a stuck
// process.
const sessionLockWait = 5 * time.Second

// lockSession serializes session writes across tossctl processes. Never hold
// it across a network call or a login.
func (s *Service) lockSession(ctx context.Context) (unlock func(), err error) {
	ctx, cancel := context.WithTimeout(ctx, sessionLockWait)
	defer cancel()
	return filelock.Lock(ctx, s.sessionFile)
}

func (s *Service) saveSession(ctx context.Context, sess *session.Session) error {
	unlock, err := s.lockSession(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	return s.store.Save(ctx, sess)
}

// refreshAndSave reloads the session and applies update before persisting,
// under the session lock, so a concurrent login/logout neither gets its fresh
// cookies clobbered nor its cleared session resurrected. A missing session
// (e.g. a concurrent logout) is an error here: callers must not recreate it.
func (s *Service) refreshAndSave(ctx context.Context, update func(*session.Session)) error {
	unlock, err := s.lockSession(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	fresh, err := s.store.Load(ctx)
	if err != nil {
		return err
	}
	update(fresh)
	return s.store.Save(ctx, fresh)
}

func (s *Service) Login(ctx context.Context) (*session.Session, error) {
	return s.LoginWith(ctx, s.loginConfig)
}

func (s *Service) LoginWith(ctx context.Context, cfg LoginConfig) (*session.Session, error) {
	result, err := s.runner.Login(ctx, cfg)
	if err != nil {
		return nil, err
	}

	// The helper-managed storage-state file holds a redundant copy of the full
	// cookie set (SESSION/UTK/LTK/FTK/XSRF-TOKEN). Remove it whether or not the
	// import below succeeds, so no live credentials stay in the cache directory.
	// User-invoked `import-playwright-state <path>` does NOT pass through here,
	// so externally-supplied files are never deleted.
	defer os.Remove(result.StorageStatePath)

	sess, err := readPlaywrightState(result.StorageStatePath)
	if err != nil {
		return nil, err
	}

	// Pin the User-Agent to the exact browser that established this session.
	// Toss's WTS API rejects fingerprint-incoherent requests, so replaying a
	// Windows/Linux login with the built-in fallback UA can be refused (403).
	// applySession lets a session header override the default UA.
	if result.UserAgent != "" {
		sess.Headers["User-Agent"] = result.UserAgent
	}

	if err := s.saveSession(ctx, sess); err != nil {
		return nil, err
	}

	return sess, nil
}

func (s *Service) Status(ctx context.Context) (Status, error) {
	sess, err := s.store.Load(ctx)
	if err != nil {
		if errors.Is(err, session.ErrNoSession) {
			return Status{
				Active:      false,
				Expired:     false,
				SessionFile: s.sessionFile,
			}, nil
		}

		return Status{}, err
	}

	status := Status{
		Active:          true,
		Expired:         sess.IsExpired(time.Now()),
		Provider:        sess.Provider,
		CookieCount:     len(sess.Cookies),
		StorageKeys:     len(sess.Storage),
		RetrievedAt:     &sess.RetrievedAt,
		ExpiresAt:       sess.ExpiresAt,
		ServerExpiresAt: sess.ServerExpiresAt,
		SessionFile:     s.sessionFile,
	}

	if s.validator != nil {
		checkedAt := time.Now().UTC()
		status.Validated = true
		status.CheckedAt = &checkedAt
		if err := s.validator.ValidateSession(ctx); err != nil {
			status.Valid = false
			status.ValidationError = err.Error()
			return status, nil
		}
		status.Valid = true

		if expiredAt, err := s.validator.GetServerExpiredAt(ctx); err == nil {
			status.ServerExpiresAt = &expiredAt
			// Best-effort persist; non-fatal on save error. The merge keeps
			// cookies saved by a concurrent login and skips entirely when a
			// concurrent logout cleared the file.
			_ = s.refreshAndSave(ctx, func(fresh *session.Session) {
				fresh.ServerExpiresAt = &expiredAt
			})
		}
	}

	return status, nil
}

// Logout clears the stored session and any storage-state file an interrupted
// login left behind. The bool reports only whether a session was cleared; a
// leftover that cannot be removed is an error but does not keep the session.
func (s *Service) Logout(ctx context.Context) (bool, error) {
	leftoverErr := s.removeLeftoverLoginState()

	if _, err := s.store.Load(ctx); err != nil {
		if errors.Is(err, session.ErrNoSession) {
			return false, leftoverErr
		}

		return false, err
	}

	unlock, err := s.lockSession(ctx)
	if err != nil {
		return false, err
	}
	defer unlock()
	if err := s.store.Clear(ctx); err != nil {
		return false, err
	}

	return true, leftoverErr
}

func (s *Service) removeLeftoverLoginState() error {
	path := s.loginConfig.StorageStatePath
	if path == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove leftover login state: %w", err)
	}
	return nil
}
