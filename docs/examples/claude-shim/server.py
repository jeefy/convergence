#!/usr/bin/env python3
"""OpenAI-compatible shim in front of `claude -p`. stdlib only. Text only, no tools."""
import json, os, subprocess, tempfile, threading, time, uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

HOST = os.environ.get("SHIM_HOST", "127.0.0.1")
PORT = int(os.environ.get("SHIM_PORT", "11500"))
TIMEOUT = int(os.environ.get("SHIM_TIMEOUT", "300"))
SEM = threading.BoundedSemaphore(int(os.environ.get("SHIM_CONCURRENCY", "2")))
MODELS = {"claude-sub-sonnet": "sonnet", "claude-sub-opus": "opus", "claude-sub-haiku": "haiku"}
WORKDIR = tempfile.mkdtemp(prefix="claude-shim-")


def text_of(c):
    if isinstance(c, list):
        return "".join(p.get("text", "") for p in c if isinstance(p, dict))
    return c or ""


def build(messages):
    system = "\n".join(text_of(m.get("content")) for m in messages if m.get("role") in ("system", "developer"))
    rest = [m for m in messages if m.get("role") not in ("system", "developer")]
    if len(rest) == 1:
        prompt = text_of(rest[0].get("content"))
    else:  # shortcut: flat transcript, fine for chat; upgrade if role fidelity matters
        prompt = "\n\n".join(f"{m.get('role', 'user').capitalize()}: {text_of(m.get('content'))}" for m in rest) + "\n\nAssistant:"
    return system, prompt


def run_claude(model, system, prompt):
    """Yield ('delta', text) and finally ('done', usage_dict)."""
    cmd = ["claude", "-p", "--output-format", "stream-json", "--verbose", "--include-partial-messages",
           "--tools", "", "--no-session-persistence", "--model", model]
    if system:
        cmd += ["--append-system-prompt", system]
    p = subprocess.Popen(cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                         text=True, cwd=WORKDIR)
    timer = threading.Timer(TIMEOUT, p.kill)
    timer.start()
    try:
        p.stdin.write(prompt)
        p.stdin.close()
        usage, err = {}, None
        for line in p.stdout:
            try:
                ev = json.loads(line)
            except ValueError:
                continue
            if ev.get("type") == "stream_event":
                d = ev["event"].get("delta", {})
                if d.get("type") == "text_delta":
                    yield "delta", d["text"]
            elif ev.get("type") == "result":
                usage = ev.get("usage", {})
                if ev.get("is_error"):
                    err = str(ev.get("result", "claude error"))[:300]
        p.wait()
        if err or p.returncode != 0:
            raise RuntimeError(err or f"claude exit {p.returncode}: {p.stderr.read()[:300]}")
        yield "done", usage
    finally:
        timer.cancel()
        if p.poll() is None:
            p.kill()


class H(BaseHTTPRequestHandler):
    def log_message(self, *a):  # no prompt content / no access log
        pass

    def send_json(self, code, obj):
        b = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)

    def err(self, code, msg, typ="server_error"):
        self.send_json(code, {"error": {"message": msg, "type": typ}})

    def do_GET(self):
        if self.path.rstrip("/") == "/v1/models":
            self.send_json(200, {"object": "list", "data": [
                {"id": m, "object": "model", "created": 0, "owned_by": "claude-shim"} for m in MODELS]})
        else:
            self.err(404, "not found", "invalid_request_error")

    def do_POST(self):
        if self.path.rstrip("/") != "/v1/chat/completions":
            return self.err(404, "not found", "invalid_request_error")
        try:
            req = json.loads(self.rfile.read(int(self.headers.get("Content-Length", 0))))
            name = req["model"]
            model = MODELS[name]
            system, prompt = build(req["messages"])
        except (ValueError, KeyError, TypeError):
            return self.err(400, "invalid request or unknown model", "invalid_request_error")
        if not SEM.acquire(blocking=False):
            return self.err(429, "too many concurrent requests", "rate_limit_error")
        try:
            self.handle_chat(req, name, model, system, prompt)
        finally:
            SEM.release()

    def handle_chat(self, req, name, model, system, prompt):
        cid, now = "chatcmpl-" + uuid.uuid4().hex, int(time.time())
        stream = bool(req.get("stream"))

        def chunk(delta, finish=None):
            return {"id": cid, "object": "chat.completion.chunk", "created": now, "model": name,
                    "choices": [{"index": 0, "delta": delta, "finish_reason": finish}]}

        def sse(o):
            self.wfile.write(b"data: " + (json.dumps(o) if o != "[DONE]" else o).encode() + b"\n\n")
            self.wfile.flush()

        gen, started, parts, usage = run_claude(model, system, prompt), False, [], {}
        try:
            for kind, val in gen:
                if kind == "done":
                    usage = val
                    break
                if not stream:
                    parts.append(val)
                    continue
                if not started:
                    self.send_response(200)
                    self.send_header("Content-Type", "text/event-stream")
                    self.send_header("Cache-Control", "no-cache")
                    self.end_headers()
                    sse(chunk({"role": "assistant", "content": ""}))
                    started = True
                sse(chunk({"content": val}))
        except Exception as e:
            if started:  # headers already sent
                sse({"error": {"message": str(e), "type": "server_error"}})
                return
            return self.err(502, str(e))
        pt = usage.get("input_tokens", 0) + usage.get("cache_creation_input_tokens", 0) + usage.get("cache_read_input_tokens", 0)
        ct = usage.get("output_tokens", 0)
        if stream:
            if not started:
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.end_headers()
                sse(chunk({"role": "assistant", "content": ""}))
            last = chunk({}, "stop")
            last["usage"] = {"prompt_tokens": pt, "completion_tokens": ct, "total_tokens": pt + ct}
            sse(last)
            sse("[DONE]")
        else:
            self.send_json(200, {"id": cid, "object": "chat.completion", "created": now, "model": name,
                                 "choices": [{"index": 0, "message": {"role": "assistant", "content": "".join(parts)},
                                              "finish_reason": "stop"}],
                                 "usage": {"prompt_tokens": pt, "completion_tokens": ct, "total_tokens": pt + ct}})


if __name__ == "__main__":
    ThreadingHTTPServer((HOST, PORT), H).serve_forever()
