package engine

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const script = `#!/bin/sh
echo "$@" >> "$FAKE_LOG"
[ -n "$FAKE_PROVIDER_LOG" ] && echo "$PODMAN_COMPOSE_PROVIDER" >> "$FAKE_PROVIDER_LOG"
[ -n "$FAKE_FAIL" ] && case "$*" in *"$FAKE_FAIL"*) echo boom >&2; exit 3;; esac
case "$*" in ps\ *"--format json"*)
  [ -n "$FAKE_WARNING" ] && echo "$FAKE_WARNING" >&2
  sep=; printf '['
  for s in $FAKE_RUNNING; do printf '%s{"Names":["cvg-%s-1"],"Labels":{"com.docker.compose.service":"%s"}}' "$sep" "$s" "$s"; sep=,; done
  echo ']'
  exit 0;;
esac
case "$*" in ps\ *|*" ps "*)
  [ -n "$FAKE_WARNING" ] && echo "$FAKE_WARNING" >&2
  for s in $FAKE_RUNNING; do echo "$s"; done
  exit 0;;
info\ *NetworkBackend*) echo "$FAKE_NETWORK_BACKEND"; exit 0;;
info\ *RemoteSocket.Path*) echo "$FAKE_SOCKET"; exit 0;;
esac
exit 0
`

func fakeBins(t *testing.T, names ...string) string {
	t.Helper()
	bin := t.TempDir()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(bin, n), []byte(script), 0o700); err != nil { //nolint:gosec // test executable; G703 false positive
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("FAKE_LOG", filepath.Join(t.TempDir(), "log"))
	t.Setenv("FAKE_FAIL", "")
	t.Setenv("FAKE_RUNNING", "gw pb")
	t.Setenv("FAKE_WARNING", "")
	return bin
}

func logOf(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(os.Getenv("FAKE_LOG")) //nolint:gosec // test-controlled path
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDetectEngine_order(t *testing.T) {
	for _, tc := range []struct {
		name      string
		installed []string
		preferred string
		want      string
	}{
		{"preferred wins", []string{"docker", "podman"}, "podman", "podman"},
		{"docker before podman", []string{"docker", "podman"}, "", "docker"},
		{"podman fallback", []string{"podman"}, "", "podman"},
		{"preferred missing falls back", []string{"docker"}, "podman", "docker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeBins(t, tc.installed...)
			e, err := DetectEngine(tc.preferred)
			if err != nil || e.Name() != tc.want {
				t.Fatalf("got %v, %v want %s", e, err, tc.want)
			}
		})
	}
}

func TestCompose_commandSelection(t *testing.T) {
	fakeBins(t, "podman")
	e, err := DetectEngine("")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ctx := t.Context()
	for name, fn := range map[string]func(context.Context, string) error{
		"up -d":                    e.Start,
		"down":                     e.Stop,
		"restart":                  e.Restart,
		"down -v --remove-orphans": e.Down,
		"pull":                     e.Pull,
	} {
		if err := fn(ctx, dir); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if err := e.Logs(ctx, dir, true, "pinball"); err != nil {
		t.Fatal(err)
	}
	got := logOf(t)
	f := filepath.Join(dir, "docker-compose.yaml")
	for _, want := range []string{
		"compose -f " + f + " up -d", "compose -f " + f + " restart", "down -v --remove-orphans",
		"pull", "logs -f pinball",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
}

func TestComposeProviderSelection(t *testing.T) {
	for _, provider := range []string{"", "auto", "podman-compose", "docker-compose"} {
		t.Run(provider, func(t *testing.T) {
			bin := fakeBins(t, "podman", "podman-compose", "docker-compose")
			t.Setenv("PODMAN_COMPOSE_PROVIDER", "inherited-provider")
			log := filepath.Join(t.TempDir(), "provider.log")
			t.Setenv("FAKE_PROVIDER_LOG", log)
			e, err := DetectEngine("podman")
			if err != nil {
				t.Fatal(err)
			}
			if err := e.SetComposeProvider(provider); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			for _, operation := range []func(context.Context, string) error{
				e.Start, e.Stop, e.Restart, e.Down, e.Pull,
			} {
				if err := operation(t.Context(), dir); err != nil {
					t.Fatal(err)
				}
			}
			if err := e.Logs(t.Context(), dir, true, "pinball"); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			want := "inherited-provider"
			if provider != "" && provider != "auto" {
				want = filepath.Join(bin, provider)
			}
			if got := string(data); got != strings.Repeat(want+"\n", 6) {
				t.Fatalf("provider selection: %q, want six uses of %q", got, want)
			}
			if _, err := e.RunningServices(t.Context(), dir); err != nil {
				t.Fatal(err)
			}
			data, err = os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(string(data), "inherited-provider\n") {
				t.Fatal("native podman ps must not receive the Compose override")
			}
		})
	}
}

func TestComposeProviderRejectsUnavailableSelection(t *testing.T) {
	for _, tc := range []struct {
		engine, provider, wantErr string
	}{
		{"podman", "podman-compose", "not available on PATH"},
		{"docker", "podman-compose", "requires engine podman"},
		{"podman", "invalid", "invalid compose_provider"},
	} {
		t.Run(tc.engine+"/"+tc.provider, func(t *testing.T) {
			fakeBins(t, tc.engine)
			e, err := DetectEngine(tc.engine)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.SetComposeProvider(tc.provider); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestCompose_errorWrapping(t *testing.T) {
	fakeBins(t, "docker")
	t.Setenv("FAKE_FAIL", "compose")
	e, err := DetectEngine("")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, err := range map[string]error{
		"start":   e.Start(t.Context(), dir),
		"pull":    e.Pull(t.Context(), dir),
		"logs":    e.Logs(t.Context(), dir, false),
		"restart": e.Restart(t.Context(), dir),
	} {
		if err == nil || !strings.Contains(err.Error(), "docker compose") || !strings.Contains(err.Error(), "failed") {
			t.Errorf("%s: %v", name, err)
		}
		if !strings.Contains(err.Error(), "exit status 3") {
			t.Errorf("%s: cause not wrapped: %v", name, err)
		}
	}
	t.Setenv("FAKE_FAIL", "")
	if _, err := e.RunningServices(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
}

func TestStartStreamsComposeOutput(t *testing.T) {
	fakeBins(t, "docker")
	t.Setenv("FAKE_FAIL", "up -d")
	e, err := DetectEngine("docker")
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := e.start(t.Context(), t.TempDir(), &stdout, &stderr); err == nil {
		t.Fatal("expected compose error")
	}
	if !strings.Contains(stderr.String(), "boom") {
		t.Fatalf("compose stderr not streamed: %q", stderr.String())
	}
}

func TestStartStreamsBeforeComposeExits(t *testing.T) {
	bin := fakeBins(t, "docker")
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\necho starting\nexec /bin/sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	e, err := DetectEngine("docker")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reader, writer := io.Pipe()
	defer func() { _ = reader.Close() }()
	done := make(chan error, 1)
	go func() {
		done <- e.start(ctx, t.TempDir(), writer, io.Discard)
		_ = writer.Close()
	}()
	line := make(chan string, 1)
	go func() {
		s, _ := bufio.NewReader(reader).ReadString('\n')
		line <- s
	}()
	select {
	case got := <-line:
		if got != "starting\n" {
			t.Errorf("streamed output = %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Error("startup output was not streamed before process exit")
	}
	cancel()
	<-done
}

func TestCheckPodmanNft(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("netavark nft check is Linux-only")
	}
	for _, tc := range []struct {
		name, engine, backend, output string
		wantErr                       bool
	}{
		{"missing JSON", "podman", "netavark", "Error: JSON support not compiled-in", true},
		{"permission error", "podman", "netavark", "Operation not permitted", false},
		{"other backend", "podman", "cni", "Error: JSON support not compiled-in", false},
		{"docker", "docker", "netavark", "Error: JSON support not compiled-in", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := fakeBins(t, tc.engine)
			if err := os.WriteFile(filepath.Join(bin, "nft"), []byte("#!/bin/sh\necho \"$FAKE_NFT_OUTPUT\" >&2\nexit 1\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("FAKE_NETWORK_BACKEND", tc.backend)
			t.Setenv("FAKE_NFT_OUTPUT", tc.output)
			e, err := DetectEngine(tc.engine)
			if err != nil {
				t.Fatal(err)
			}
			err = e.CheckPodmanNft(t.Context())
			if (err != nil) != tc.wantErr {
				t.Fatalf("got %v, want error %v", err, tc.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), "JSON support not compiled-in") {
				t.Fatalf("missing diagnostic: %v", err)
			}
		})
	}
}

func TestPodmanSocket(t *testing.T) {
	fakeBins(t, "podman")
	e, err := DetectEngine("podman")
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "podman.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	t.Setenv("FAKE_SOCKET", socket)
	got, err := e.PodmanSocket(t.Context())
	if err != nil || got != socket {
		t.Fatalf("got %q, %v; want %q", got, err, socket)
	}
	t.Setenv("FAKE_SOCKET", filepath.Join(t.TempDir(), "missing.sock"))
	if _, err := e.PodmanSocket(t.Context()); err == nil || !strings.Contains(err.Error(), "podman.socket") {
		t.Fatalf("expected socket setup hint, got %v", err)
	}
	file, err := os.CreateTemp(t.TempDir(), "not-socket")
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_SOCKET", file.Name())
	if _, err := e.PodmanSocket(t.Context()); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("expected non-socket error, got %v", err)
	}
}

func TestRunningServices(t *testing.T) {
	for _, name := range []string{"docker", "podman"} {
		t.Run(name, func(t *testing.T) {
			fakeBins(t, name)
			e, err := DetectEngine("")
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			t.Setenv("FAKE_WARNING", "engine warning")
			got, err := e.RunningServices(t.Context(), dir)
			if err != nil || len(got) != 2 || got[0] != "gw" || got[1] != "pb" {
				t.Fatalf("got %v %v", got, err)
			}
			want := "compose -f " + filepath.Join(dir, "docker-compose.yaml") + " ps --services --filter status=running"
			if name == "podman" {
				want = "ps --filter label=com.docker.compose.project.config_files=" +
					filepath.Join(dir, "docker-compose.yaml") +
					` --filter status=running --format json`
			}
			if got := strings.TrimSpace(logOf(t)); got != want {
				t.Fatalf("command = %q, want %q", got, want)
			}

			t.Setenv("FAKE_RUNNING", "")
			got, err = e.RunningServices(t.Context(), dir)
			if err != nil || len(got) != 0 {
				t.Fatalf("idle stack: got %v %v", got, err)
			}

			t.Setenv("FAKE_FAIL", "ps")
			_, err = e.RunningServices(t.Context(), dir)
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 3 || !strings.Contains(err.Error(), "boom") {
				t.Fatalf("expected wrapped exit error and stderr, got %v", err)
			}
		})
	}
	bad := &ComposeEngine{binary: filepath.Join(t.TempDir(), "missing")}
	if _, err := bad.RunningServices(t.Context(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "ps failed") {
		t.Fatalf("got %v", err)
	}
}

// No podman ps template works on every supported release: 4.x has no Label
// helper and 6.x shadows the Labels map with a string, so read the JSON.
func TestPodmanServicesFromJSON(t *testing.T) {
	// Shape of `podman ps --format json` (Labels is a map in 4.9 through 6.2).
	out := `[
  {"Id": "1f2e", "Names": ["cvg-pinball-1"], "State": "running",
   "Labels": {"com.docker.compose.project": "cvg", "com.docker.compose.service": "pinball"}},
  {"Id": "3a4b", "Names": ["cvg-agentgateway-1"], "State": "running",
   "Labels": {"com.docker.compose.service": "agentgateway", "io.podman.compose.version": "1.6.0"}},
  {"Id": "5c6d", "Names": ["unlabeled"], "State": "running", "Labels": null}
]
`
	got, err := podmanServices([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"pinball", "agentgateway"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got, err := podmanServices([]byte("[]\n")); err != nil || len(got) != 0 {
		t.Fatalf("no containers: got %v %v", got, err)
	}
	// What a Go template over podman 6's Labels string prints.
	if _, err := podmanServices([]byte("PODMAN_SYSTEMD_UNIT=x.service,io.buildah.version=1.43.2\n")); err == nil {
		t.Fatal("expected an error for output that is not JSON")
	}
}

func TestPortConflictError_unwrapsAndNamesPort(t *testing.T) {
	inner := errors.New("bind: address already in use")
	err := &PortConflictError{Service: "pinball", Addr: "127.0.0.1:9201", Err: inner}
	if !errors.Is(err, inner) || !strings.Contains(err.Error(), "127.0.0.1:9201") || !strings.Contains(err.Error(), "pinball") {
		t.Errorf("bad: %v", err)
	}
}

func TestCheckHealth(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	host, ps, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ := strconv.Atoi(ps)
	e := &ComposeEngine{binary: "docker"}

	if err := e.CheckHealth(t.Context(), host, port); err != nil {
		t.Fatal(err)
	}
	status = http.StatusServiceUnavailable
	if err := e.CheckHealth(t.Context(), host, port); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("got %v", err)
	}
	if err := e.CheckHealth(t.Context(), "127.0.0.1", 1); err == nil || !strings.Contains(err.Error(), "connection failed") {
		t.Fatalf("got %v", err)
	}
}

func TestWaitHealthy_timesOutWithLastError(t *testing.T) {
	e := &ComposeEngine{binary: "docker"}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	err := e.WaitHealthy(ctx, "127.0.0.1", 1)
	if err == nil || !strings.Contains(err.Error(), "not healthy") || !strings.Contains(err.Error(), "connection failed") {
		t.Fatalf("got %v", err)
	}
}

func TestWaitHealthy_succeedsAfterRetry(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls < 2 {
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer srv.Close()
	host, ps, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ := strconv.Atoi(ps)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := (&ComposeEngine{binary: "docker"}).WaitHealthy(ctx, host, port); err != nil {
		t.Fatal(err)
	}
}

func TestCheckPortsFree_stopsAtFirstConflict(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	taken := ln.Addr().(*net.TCPAddr).Port
	err = CheckPortsFree("127.0.0.1", namedPorts(taken))
	if err == nil || !strings.Contains(err.Error(), strconv.Itoa(taken)) {
		t.Fatalf("got %v", err)
	}
}
