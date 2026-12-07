# claude-shim

A small OpenAI-compatible server (`/v1/chat/completions`, streaming and not, plus `/v1/models`) in front of `claude -p`, so a Claude Code subscription (OAuth login) can be used as a Convergence passthrough model. See "Using a Claude Code subscription" in [docs/models.md](../../models.md).

- Models: `claude-sub-sonnet`, `claude-sub-opus`, `claude-sub-haiku`.
- Text only: `tools` in requests are ignored.
- Environment: `SHIM_HOST` (default `127.0.0.1`), `SHIM_PORT` (`11500`), `SHIM_CONCURRENCY` (`2`), `SHIM_TIMEOUT` (`300` s).
- No authentication and no prompt logging. Bind `SHIM_HOST` only to an address your gateway can reach and the network cannot (for example the cluster bridge address).

Requires Python 3 and a `claude` CLI that is already logged in as the same user.

```sh
python3 server.py                      # try it
curl -s http://127.0.0.1:11500/v1/models
```

As a service: copy `server.py` to `~/claude-shim/`, `claude-shim.service` to `~/.config/systemd/user/`, adjust `SHIM_HOST` and `PATH`, then `systemctl --user enable --now claude-shim`.

Use of a subscription this way is subject to Anthropic's terms and plan limits; check them first.
