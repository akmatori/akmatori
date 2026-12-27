import hashlib, os, sys, time, uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

HERE = os.path.dirname(os.path.abspath(__file__))
SPOOL, DATA = os.path.join(HERE, "spool"), os.path.join(HERE, "data")
pending = {}

def log(msg):
    sys.stdout.write(time.strftime("%FT%TZ ", time.gmtime()) + msg + "\n")

def store(name, body, digest):
    uid = uuid.uuid4().hex
    part = open(os.path.join(SPOOL, uid + ".part"), "w+b")
    pending[uid] = part
    part.write(body)
    part.flush()
    if hashlib.sha256(body).hexdigest() != digest:
        os.unlink(part.name)
        return 422, "checksum mismatch"
    os.replace(part.name, os.path.join(DATA, name))
    pending.pop(uid).close()
    return 201, "stored"

class Handler(BaseHTTPRequestHandler):
    def reply(self, code, text):
        self.send_response(code)
        self.send_header("Content-Length", str(len(text)))
        self.end_headers()
        self.wfile.write(text.encode())

    def do_GET(self):
        self.reply(200, "ok")

    def do_POST(self):
        name = os.path.basename(self.path)
        body = self.rfile.read(int(self.headers["Content-Length"]))
        try:
            code, text = store(name, body, self.headers.get("X-Sha256"))
        except OSError as e:
            code, text = 500, f"OSError: [Errno {e.errno}] {e.strerror}"
        log(f"POST {self.path} {code} {text}")
        self.reply(code, text)

    def log_message(self, *args):
        pass

log("upload-api 4.1.0 started")
ThreadingHTTPServer(("127.0.0.1", 8085), Handler).serve_forever()
