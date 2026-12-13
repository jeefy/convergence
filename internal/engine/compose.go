package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/jeefy/convergence/internal/config"
)

// ErrNoEngine is returned when neither docker nor podman is installed.
var ErrNoEngine = errors.New("no container engine found: install Docker (https://docs.docker.com/get-docker/) or Podman (https://podman.io/docs/installation) and make sure it is on your PATH")

type ComposeEngine struct {
	binary          string
	composeProvider string
}

// DetectEngine prefers the configured engine, then docker, then podman.
func DetectEngine(preferred string) (*ComposeEngine, error) {
	candidates := []string{}
	if preferred != "" {
		candidates = append(candidates, preferred)
	}
	candidates = append(candidates, "docker", "podman")

	for _, c := range candidates {
		if path, err := exec.LookPath(c); err == nil {
			return &ComposeEngine{binary: path}, nil
		}
	}
	return nil, ErrNoEngine
}

func (e *ComposeEngine) Name() string {
	return filepath.Base(e.binary)
}

func (e *ComposeEngine) SetComposeProvider(provider string) error {
	cfg := config.Config{Engine: e.Name(), ComposeProvider: provider}
	if err := cfg.ValidateComposeProvider(); err != nil {
		return err
	}
	if provider == "" || provider == "auto" {
		e.composeProvider = ""
		return nil
	}
	path, err := exec.LookPath(provider)
	if err != nil {
		return fmt.Errorf("compose provider %q is not available on PATH: %w", provider, err)
	}
	e.composeProvider = path
	return nil
}

// ComposeCommand preserves Podman's provider selection unless explicitly overridden.
func ComposeCommand(ctx context.Context, binary, provider string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, binary, append([]string{"compose"}, args...)...)
	if provider != "" && provider != "auto" {
		cmd.Env = append(os.Environ(), "PODMAN_COMPOSE_PROVIDER="+provider)
	}
	return cmd
}

func (e *ComposeEngine) composeCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	fullArgs := append([]string{"-f", filepath.Join(dir, "docker-compose.yaml")}, args...)
	cmd := ComposeCommand(ctx, e.binary, e.composeProvider, fullArgs...)
	cmd.Dir = dir
	return cmd
}

func (e *ComposeEngine) runCompose(ctx context.Context, dir string, args ...string) error {
	out, err := e.composeCmd(ctx, dir, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s compose %s failed: %w (output: %s)", e.Name(), strings.Join(args, " "), err, string(out))
	}
	return nil
}

func (e *ComposeEngine) Start(ctx context.Context, dir string) error {
	return e.start(ctx, dir, os.Stdout, os.Stderr)
}

func (e *ComposeEngine) start(ctx context.Context, dir string, stdout, stderr io.Writer) error {
	cmd := e.composeCmd(ctx, dir, "up", "-d")
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s compose up -d failed: %w", e.Name(), err)
	}
	return nil
}

// CheckPodmanNft detects the specific netavark failure before Compose starts.
func (e *ComposeEngine) CheckPodmanNft(ctx context.Context) error {
	if e.Name() != "podman" || runtime.GOOS != "linux" {
		return nil
	}
	nft, err := exec.LookPath("nft")
	if err != nil {
		return nil
	}
	checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	backend, err := exec.CommandContext(checkCtx, e.binary, "info", "--format", "{{.Host.NetworkBackend}}").Output()
	if err != nil || strings.TrimSpace(string(backend)) != "netavark" {
		return ctx.Err()
	}
	out, _ := exec.CommandContext(checkCtx, nft, "-j", "list", "ruleset").CombinedOutput()
	if strings.Contains(string(out), "JSON support not compiled-in") {
		return fmt.Errorf("podman netavark cannot use %s: nft JSON support not compiled-in; install or select an nft binary with JSON support (for Homebrew, see README troubleshooting)", nft)
	}
	return ctx.Err()
}

// PodmanSocket locates the local Podman API socket for OpenShell.
func (e *ComposeEngine) PodmanSocket(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, e.binary, "info", "--format", "{{.Host.RemoteSocket.Path}}").Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", fmt.Errorf("finding Podman API socket: %w (stderr: %s)", err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return "", fmt.Errorf("finding Podman API socket: %w", err)
	}
	path := strings.TrimSpace(string(out))
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("invalid Podman API socket path %q", path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("podman API socket %s is unavailable: %w; enable the Podman API socket (for example, systemctl --user enable --now podman.socket)", path, err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return "", fmt.Errorf("podman API socket %s is not a socket", path)
	}
	conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", path)
	if err != nil {
		return "", fmt.Errorf("connecting to Podman API socket %s: %w; check that podman.socket is active", path, err)
	}
	if err := conn.Close(); err != nil {
		return "", fmt.Errorf("closing Podman API socket connection: %w", err)
	}
	return path, nil
}

func (e *ComposeEngine) Stop(ctx context.Context, dir string) error {
	return e.runCompose(ctx, dir, "down")
}

func (e *ComposeEngine) Restart(ctx context.Context, dir string) error {
	return e.runCompose(ctx, dir, "restart")
}

// Down removes containers, networks and named volumes of the stack.
func (e *ComposeEngine) Down(ctx context.Context, dir string) error {
	return e.runCompose(ctx, dir, "down", "-v", "--remove-orphans")
}

func (e *ComposeEngine) Prune(ctx context.Context, dir string) error {
	cmd := exec.CommandContext(ctx, e.binary, "system", "prune", "-f")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s system prune failed: %w (output: %s)", e.Name(), err, string(out))
	}
	return nil
}

// Pull fetches the images referenced by the compose file, streaming progress.
func (e *ComposeEngine) Pull(ctx context.Context, dir string) error {
	cmd := e.composeCmd(ctx, dir, "pull")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s compose pull failed: %w", e.Name(), err)
	}
	return nil
}

// Logs streams service logs to the terminal.
func (e *ComposeEngine) Logs(ctx context.Context, dir string, follow bool, services ...string) error {
	args := []string{"logs"}
	if follow {
		args = append(args, "-f")
	}
	cmd := e.composeCmd(ctx, dir, append(args, services...)...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s compose logs failed: %w", e.Name(), err)
	}
	return nil
}

// RunningServices returns the names of running compose services.
func (e *ComposeEngine) RunningServices(ctx context.Context, dir string) ([]string, error) {
	cmd := e.composeCmd(ctx, dir, "ps", "--services", "--filter", "status=running")
	operation := "compose ps"
	if e.Name() == "podman" {
		operation = "ps"
		composeFile, err := filepath.Abs(filepath.Join(dir, "docker-compose.yaml"))
		if err != nil {
			return nil, fmt.Errorf("resolving compose file: %w", err)
		}
		// Both Compose providers set these labels; podman-compose lacks the
		// Docker Compose ps flags. Scope by file to honor project-name overrides.
		cmd = exec.CommandContext(ctx, e.binary, "ps",
			"--filter", "label=com.docker.compose.project.config_files="+composeFile,
			"--filter", "status=running",
			"--format", "json")
		cmd.Dir = dir
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s %s failed: %w (stderr: %s)", e.Name(), operation, err, strings.TrimSpace(stderr.String()))
	}
	if e.Name() == "podman" {
		return podmanServices(out)
	}
	return strings.Fields(string(out)), nil
}

// podmanServices reads compose service names from `podman ps --format json`.
// No ps template works on every supported Podman: 4.x has no Label helper and
// 6.x shadows the Labels map with a string. The JSON Labels map is stable.
func podmanServices(out []byte) ([]string, error) {
	var rows []struct {
		Labels map[string]string `json:"Labels"`
	}
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("parsing podman ps JSON: %w", err)
	}
	var services []string
	for _, r := range rows {
		if s := r.Labels["com.docker.compose.service"]; s != "" {
			services = append(services, s)
		}
	}
	return services, nil
}

// PortConflictError names a host port that something else already holds.
type PortConflictError struct {
	Service string
	Addr    string
	Err     error
}

func (e *PortConflictError) Error() string {
	return fmt.Sprintf("port %s (needed by %s) is already in use: %v; stop the other process or change gateway_port/bind_address in ~/.convergence/config.yaml", e.Addr, e.Service, e.Err)
}

func (e *PortConflictError) Unwrap() error { return e.Err }

// CheckPortsFree verifies each port can be bound on bindAddress.
func CheckPortsFree(bindAddress string, ports []config.NamedPort) error {
	for _, p := range ports {
		addr := net.JoinHostPort(bindAddress, strconv.Itoa(p.Port))
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return &PortConflictError{Service: p.Name, Addr: addr, Err: err}
		}
		if err := ln.Close(); err != nil {
			return fmt.Errorf("releasing probe listener %s: %w", addr, err)
		}
	}
	return nil
}

func (e *ComposeEngine) CheckHealth(ctx context.Context, host string, port int) error {
	url := fmt.Sprintf("http://%s/v1/models", net.JoinHostPort(host, strconv.Itoa(port)))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("gateway connection failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }() // read-only response body
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("gateway returned status %d", resp.StatusCode)
	}
	return nil
}

// WaitHealthy polls CheckHealth until it succeeds or ctx expires.
func (e *ComposeEngine) WaitHealthy(ctx context.Context, host string, port int) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		err := e.CheckHealth(ctx, host, port)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("gateway not healthy: %w", err)
		case <-ticker.C:
		}
	}
}
