package doctor

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/jeefy/convergence/internal/config"
	"github.com/jeefy/convergence/internal/models"
	"github.com/jeefy/convergence/internal/templates"
)

// directKeys are the keys of the shared anthropic and openai providers under
// provider direct. 'convergence init' stores them in config.yaml and every
// render copies them to .env, so exporting them has no effect.
var directKeys = []struct{ family, env, flag string }{
	{models.UpstreamAnthropic, "ANTHROPIC_API_KEY", "--anthropic-key"},
	{models.UpstreamOpenAI, "OPENAI_API_KEY", "--openai-key"},
}

// CheckKeys warns when an API key the gateway reads is missing or blank in
// .env: passthrough and failover api_key_env names, OPENROUTER_API_KEY and,
// under provider direct, the shared key of each family in use. Requests
// through a blank key get 401, which a failover chain treats as a failure and
// skips, so the step would otherwise fail quietly. Only key names are
// reported, never values.
func CheckKeys(e *Env) []Result {
	const name = "provider keys"
	res, err := models.ForConfig(e.Cfg, e.Dir)
	if err != nil {
		// Not shown: the error can quote models.yaml, such as a key pasted
		// where an env var name belongs.
		return []Result{{name, Warn, "the model mapping does not load, so no key was checked", "run 'convergence models' to see the error"}}
	}
	keys := res.KeyEnvs()        // taken from the environment on start and restart
	flags := map[string]string{} // keys that 'convergence init' sets instead
	if e.Cfg.Provider == config.ProviderDirect {
		for _, d := range directKeys {
			if res.UsesFamily(d.family) {
				keys = append(keys, d.env)
				flags[d.env] = d.flag
			}
		}
	}
	if len(keys) == 0 {
		return []Result{{name, Info, "no api_key_env, OpenRouter or direct provider key in use", ""}}
	}
	set, err := templates.ReadEnv(filepath.Join(e.Dir, templates.EnvFile))
	if err != nil {
		return []Result{{name, Warn, "keys not checked: " + err.Error(), "make .env a regular file this user can read"}}
	}
	var blank, export, initFlags []string
	for _, k := range keys {
		if strings.TrimSpace(set[k]) != "" {
			continue
		}
		blank = append(blank, k)
		if f := flags[k]; f != "" {
			initFlags = append(initFlags, f+" <key>")
		} else {
			export = append(export, k)
		}
	}
	if len(blank) == 0 {
		return []Result{{name, Pass, fmt.Sprintf("%d key(s) set", len(keys)), ""}}
	}
	them := "them"
	if len(blank) == 1 {
		them = "it"
	}
	var fix []string
	if len(export) > 0 {
		fix = append(fix, "export "+strings.Join(export, ", "))
	}
	if len(initFlags) > 0 {
		fix = append(fix, "run 'convergence init "+strings.Join(initFlags, " ")+"'")
	}
	return []Result{{name, Warn,
		"not set in .env: " + strings.Join(blank, ", ") + " (requests that use " + them + " get 401; a failover chain skips such a step)",
		strings.Join(fix, " and ") + ", then run 'convergence restart'"}}
}
