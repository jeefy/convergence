"""OpenAI-compatible stub upstream (stdlib only). Echoes the last user message.
Records every received request body to /tmp/received.log (one JSON per line)
and serves it at GET /_received. Anthropic /messages requests are logged only as
auth headers, to /tmp/headers.log (GET /_headers). Every POST with a JSON object
body, /messages included, is also logged with its path, model, auth headers and
body to /tmp/requests.log (GET /_requests). A model whose name starts with
status-NNN, NNN a 4xx or 5xx code not followed by another digit, answers HTTP
NNN."""
import json, re, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

LOG = "/tmp/received.log"
HLOG = "/tmp/headers.log"
REQLOG = "/tmp/requests.log"
LOGS = {"/_received": LOG, "/_headers": HLOG, "/_requests": REQLOG}
STATUS = re.compile(r"^status-([45][0-9]{2})(?![0-9])")


class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *a):
        sys.stderr.write("stub: " + fmt % a + "\n")

    def _send(self, code, body, ctype="application/json"):
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path.startswith("/v1/models") or self.path == "/api/tags":
            m = [{"id": "stub", "object": "model"}]
            self._send(200, json.dumps({"object": "list", "data": m, "models": [{"name": "stub"}]}).encode())
        elif self.path in LOGS:
            try:
                data = open(LOGS[self.path], "rb").read()
            except FileNotFoundError:
                data = b""
            self._send(200, data, "text/plain")
        elif self.path == "/":
            # the compose copilot-api healthcheck, so the stub can stand in for that service
            self._send(200, b"ok", "text/plain")
        else:
            self._send(404, b"{}")

    def do_POST(self):
        n = int(self.headers.get("Content-Length", 0))
        raw = self.rfile.read(n)
        if not self.path.rstrip("/").endswith("/messages"):
            with open(LOG, "ab") as f:
                f.write(raw.replace(b"\n", b" ") + b"\n")
        try:
            req = json.loads(raw)
        except ValueError:
            return self._send(400, b'{"error":"bad json"}')
        if not isinstance(req, dict):
            return self._send(400, b'{"error":"not an object"}')
        # every path, Messages included, written before the reply: the failover e2e
        # reads it as soon as its request returns, to see which upstream got what
        entry = {k: self.headers.get(k, "") for k in ("authorization", "x-api-key")}
        entry.update(path=self.path, model=req.get("model", ""), body=req)
        with open(REQLOG, "a") as f:
            f.write(json.dumps(entry, sort_keys=True) + "\n")
        status = STATUS.match(str(entry["model"]))
        if status:
            # failure mode picked by model name, e.g. status-503-primary answers 503
            err = {"error": {"message": "stub status " + status.group(1), "type": "stub"}}
            return self._send(int(status.group(1)), json.dumps(err).encode())
        if self.path.rstrip("/").endswith("/messages"):
            # Anthropic Messages (passthrough endpoints with provider anthropic)
            h = {k: self.headers.get(k, "") for k in ("authorization", "x-api-key", "anthropic-beta")}
            h["model"] = req.get("model", "")
            with open(HLOG, "a") as f:
                f.write(json.dumps(h, sort_keys=True) + "\n")
            resp = {"id": "msg-stub", "type": "message", "role": "assistant", "model": h["model"],
                    "content": [{"type": "text", "text": "ok"}], "stop_reason": "end_turn",
                    "usage": {"input_tokens": 7, "output_tokens": 5}}
            return self._send(200, json.dumps(resp).encode())
        if self.path.rstrip("/").endswith("/responses"):
            # OpenAI Responses API: agentgateway converts Anthropic /v1/messages into this
            resp = {"id": "resp-stub", "object": "response", "created_at": 1, "status": "completed",
                    "model": req.get("model", "stub"),
                    "output": [{"type": "message", "id": "msg-stub", "status": "completed", "role": "assistant",
                                "content": [{"type": "output_text", "text": "ok", "annotations": []}]}],
                    "usage": {"input_tokens": 7, "output_tokens": 5, "total_tokens": 12,
                              "input_tokens_details": {"cached_tokens": 0},
                              "output_tokens_details": {"reasoning_tokens": 0}}}
            return self._send(200, json.dumps(resp).encode())
        users = [m for m in req.get("messages", []) if m.get("role") == "user"]
        content = users[-1].get("content", "") if users else ""
        if isinstance(content, list):
            content = "".join(p.get("text", "") for p in content)
        model = req.get("model", "stub")
        base = {"id": "chatcmpl-stub", "created": 1, "model": model}
        if req.get("stream"):
            chunks = []
            half = len(content) // 2
            for i, piece in enumerate([content[:half], content[half:]]):
                d = {"role": "assistant", "content": piece} if i == 0 else {"content": piece}
                chunks.append({**base, "object": "chat.completion.chunk",
                               "choices": [{"index": 0, "delta": d, "finish_reason": None}]})
            chunks.append({**base, "object": "chat.completion.chunk",
                           "choices": [{"index": 0, "delta": {}, "finish_reason": "stop"}],
                           "usage": {"prompt_tokens": 7, "completion_tokens": 5, "total_tokens": 12}})
            body = "".join("data: %s\n\n" % json.dumps(c) for c in chunks) + "data: [DONE]\n\n"
            return self._send(200, body.encode(), "text/event-stream")
        resp = {**base, "object": "chat.completion",
                "choices": [{"index": 0, "message": {"role": "assistant", "content": content},
                             "finish_reason": "stop"}],
                "usage": {"prompt_tokens": 7, "completion_tokens": 5, "total_tokens": 12}}
        self._send(200, json.dumps(resp).encode())


# An optional first argument is the listen port (default 8080); copilot-api's is 4141.
ThreadingHTTPServer(("0.0.0.0", int(sys.argv[1]) if len(sys.argv) > 1 else 8080), H).serve_forever()
