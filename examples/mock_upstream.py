#!/usr/bin/env python3
"""Tiny mock upstream (GitHub-like) on :9911 for the demo."""
import http.server, json
n=[0]
class H(http.server.BaseHTTPRequestHandler):
    def _r(self):
        l=int(self.headers.get('Content-Length') or 0); self.rfile.read(l)
        b=b'{"ok":true}'
        if self.command=='POST' and self.path.endswith('/issues'):
            n[0]+=1; b=json.dumps({"number":n[0]}).encode()
        self.send_response(200); self.send_header('Content-Type','application/json'); self.send_header('Content-Length',str(len(b))); self.end_headers(); self.wfile.write(b)
        print(self.command,self.path,flush=True)
    do_GET=do_POST=do_PATCH=do_DELETE=_r
    def log_message(self,*a): pass
http.server.HTTPServer(('127.0.0.1',9911),H).serve_forever()
