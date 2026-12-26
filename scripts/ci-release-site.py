"""A release for tests: `ci-release-site.py DIR VERSION PORT` serves the files
in DIR the way GitHub serves those of release vVERSION."""
import http.server, os, sys

root, version, port = os.path.abspath(sys.argv[1]), sys.argv[2], int(sys.argv[3])


class Handler(http.server.SimpleHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/latest":
            self.send_response(302)
            self.send_header("Location", f"http://127.0.0.1:{port}/tag/v{version}")
            self.send_header("Content-Length", "0")
            self.end_headers()
        else:
            super().do_GET()

    def translate_path(self, path):
        prefix = f"/download/v{version}/"
        return os.path.join(root, os.path.basename(path)) if path.startswith(prefix) else os.path.join(root, "none")


http.server.ThreadingHTTPServer(("127.0.0.1", port), Handler).serve_forever()
