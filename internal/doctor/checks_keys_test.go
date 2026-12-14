package doctor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeefy/convergence/internal/config"
)

func TestCheckKeys(t *testing.T) {
	const models = "passthrough:\n" +
		"  cloud: {provider: ollama, model: glm-5.2, base_url: 'https://ollama.example', api_key_env: E2E_CLOUD_KEY}\n" +
		"  other: {provider: openai, model: gpt-x, base_url: 'https://openai.example/v1', api_key_env: E2E_OTHER_KEY}\n"
	write := func(t *testing.T, dir, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(t *testing.T, e *Env, want Result) {
		t.Helper()
		if rs := CheckKeys(e); len(rs) != 1 || rs[0] != want {
			t.Fatalf("got  %+v\nwant %+v", rs, want)
		}
	}
	warn := func(detail, hint string) Result { return Result{"provider keys", Warn, detail, hint} }

	t.Run("no keys referenced", func(t *testing.T) {
		check(t, newEnv(t), Result{"provider keys", Info, "no api_key_env, OpenRouter or direct provider key in use", ""})
	})
	t.Run("all keys set", func(t *testing.T) {
		e := newEnv(t)
		write(t, e.Dir, "models.yaml", models)
		write(t, e.Dir, ".env", "STANDIN_SALT='s'\nE2E_CLOUD_KEY='fake-cloud-key'\nE2E_OTHER_KEY='fake-other-key'\n")
		check(t, e, Result{"provider keys", Pass, "2 key(s) set", ""})
	})
	t.Run("empty and missing keys warn by name only", func(t *testing.T) {
		e := newEnv(t)
		write(t, e.Dir, "models.yaml", models)
		write(t, e.Dir, ".env", "STANDIN_SALT='s'\nE2E_CLOUD_KEY=''\n")
		check(t, e, warn("not set in .env: E2E_CLOUD_KEY, E2E_OTHER_KEY (requests that use them get 401; a failover chain skips such a step)",
			"export E2E_CLOUD_KEY, E2E_OTHER_KEY, then run 'convergence restart'"))
	})
	t.Run("no .env file warns for every key", func(t *testing.T) {
		e := newEnv(t)
		write(t, e.Dir, "models.yaml", models)
		rs := CheckKeys(e)
		if len(rs) != 1 || rs[0].Status != Warn || !strings.Contains(rs[0].Detail, "E2E_CLOUD_KEY, E2E_OTHER_KEY") {
			t.Fatalf("got %+v", rs)
		}
	})
	t.Run("blank and CRLF empty values are not set", func(t *testing.T) {
		e := newEnv(t)
		write(t, e.Dir, "models.yaml", models)
		write(t, e.Dir, ".env", "E2E_CLOUD_KEY=' '\r\nE2E_OTHER_KEY=''\r\n")
		rs := CheckKeys(e)
		if len(rs) != 1 || rs[0].Status != Warn || !strings.Contains(rs[0].Detail, "E2E_CLOUD_KEY, E2E_OTHER_KEY") {
			t.Fatalf("got %+v", rs)
		}
	})
	t.Run("failover step reads OPENROUTER_API_KEY", func(t *testing.T) {
		e := newEnv(t)
		write(t, e.Dir, "models.yaml", "failover:\n  claude-haiku-5.5:\n    - {provider: openrouter, model: anthropic/claude-haiku-5.5}\n")
		write(t, e.Dir, ".env", "STANDIN_SALT='s'\n")
		check(t, e, warn("not set in .env: OPENROUTER_API_KEY (requests that use it get 401; a failover chain skips such a step)",
			"export OPENROUTER_API_KEY, then run 'convergence restart'"))
		write(t, e.Dir, ".env", "STANDIN_SALT='s'\nOPENROUTER_API_KEY='fake-openrouter-key'\n")
		check(t, e, Result{"provider keys", Pass, "1 key(s) set", ""})
	})
	t.Run("provider direct checks the shared key of each family in use", func(t *testing.T) {
		e := newEnv(t)
		e.Cfg.Provider = config.ProviderDirect
		write(t, e.Dir, ".env", "ANTHROPIC_API_KEY=''\nOPENAI_API_KEY=''\n")
		check(t, e, warn("not set in .env: ANTHROPIC_API_KEY (requests that use it get 401; a failover chain skips such a step)",
			"run 'convergence init --anthropic-key <key>', then run 'convergence restart'"))
		write(t, e.Dir, "models.yaml", "passthrough:\n"+
			"  cloud: {provider: ollama, model: glm-5.2, base_url: 'https://ollama.example', api_key_env: E2E_CLOUD_KEY}\n"+
			"failover:\n  claude-haiku-5.5:\n    - {provider: openai, model: gpt-x}\n")
		write(t, e.Dir, ".env", "ANTHROPIC_API_KEY='fake-anthropic-key'\nOPENAI_API_KEY=''\n")
		check(t, e, warn("not set in .env: E2E_CLOUD_KEY, OPENAI_API_KEY (requests that use them get 401; a failover chain skips such a step)",
			"export E2E_CLOUD_KEY and run 'convergence init --openai-key <key>', then run 'convergence restart'"))
		write(t, e.Dir, ".env", "ANTHROPIC_API_KEY='fake-anthropic-key'\nOPENAI_API_KEY='fake-openai-key'\nE2E_CLOUD_KEY='fake-cloud-key'\n")
		check(t, e, Result{"provider keys", Pass, "3 key(s) set", ""})
	})
	t.Run("only provider direct reads the shared keys from .env", func(t *testing.T) {
		e := newEnv(t)
		write(t, e.Dir, "models.yaml", "passthrough:\n  gpt: {provider: openai, model: gpt-x}\n")
		check(t, e, Result{"provider keys", Info, "no api_key_env, OpenRouter or direct provider key in use", ""})
	})
	t.Run("values are never printed", func(t *testing.T) {
		e := newEnv(t)
		write(t, e.Dir, "models.yaml", models)
		write(t, e.Dir, ".env", "E2E_CLOUD_KEY='fake-cloud-key'\nE2E_OTHER_KEY=''\n")
		rs := CheckKeys(e)
		if len(rs) != 1 || strings.Contains(rs[0].Detail+rs[0].Hint, "fake-cloud-key") {
			t.Fatalf("value leaked: %+v", rs)
		}
	})
	t.Run("a mapping that does not load warns without the error", func(t *testing.T) {
		e := newEnv(t)
		// The models.yaml error quotes the pasted key; the row must not.
		write(t, e.Dir, "models.yaml", "passthrough:\n  x: {provider: openai, model: m, base_url: 'https://x.example', api_key_env: 'sk-fake-pasted-0000'}\n")
		check(t, e, warn("the model mapping does not load, so no key was checked", "run 'convergence models' to see the error"))
	})
	t.Run("an unreadable .env warns", func(t *testing.T) {
		e := newEnv(t)
		write(t, e.Dir, "models.yaml", models)
		if err := os.Mkdir(filepath.Join(e.Dir, ".env"), 0o700); err != nil {
			t.Fatal(err)
		}
		rs := CheckKeys(e)
		if len(rs) != 1 || rs[0].Status != Warn || !strings.HasPrefix(rs[0].Detail, "keys not checked: reading .env: ") || rs[0].Hint != "make .env a regular file this user can read" {
			t.Fatalf("got %+v", rs)
		}
	})
}

func TestRunIncludesCheckKeys(t *testing.T) {
	f := &fakeStack{respond: func(string) (int, string) { return 200, `{}` }}
	e := f.env(t)
	e.OllamaURL = e.GatewayURL // keep the ollama models check on the fake server
	e.Run = func(*exec.Cmd) error { return nil }
	e.Services = fakeSvc{}
	n := 0
	for _, r := range Run(context.Background(), e, Options{}) {
		if r.Name == "provider keys" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("Run returned %d provider keys rows, want 1", n)
	}
}
