#!/usr/bin/env python3
"""Fake Authentik and Headscale APIs for tests/smoke.sh.

Usage: fake_api.py STATE_DIR

Listens on a free port on 127.0.0.1 and writes it to STATE_DIR/port. Serves the policy in
STATE_DIR/policy and saves every policy written to it there, counting writes in
STATE_DIR/writes. Appends the ID of every node it expires to STATE_DIR/expired.
"""
import json
import pathlib
import re
import sys
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlsplit

AUTHENTIK_TOKEN = "authentik-token"
HEADSCALE_KEY = "headscale-key"
GROUPS = {
    "headscale-ops": [{"email": "carol@example.com", "is_active": True}],
    "headscale-admins": [
        {"email": "Alice@Example.com", "is_active": True},
        {"email": "bob@example.com", "is_active": False},
    ],
    "headscale-dev": [{"email": "bob@example.com", "is_active": True}],
    "headscale": [{"email": "alice@example.com", "is_active": True}, {"email": "carol@example.com", "is_active": True}],
}
HEADSCALE_USERS = [{"email": f"{name}@example.com"} for name in ("alice", "bob", "carol", "dave")]


def node(node_id, name, user, email, provider="oidc", tags=()):
    return {"id": str(node_id), "givenName": name, "expiry": None, "tags": list(tags),
            "user": {"name": user, "email": email, "provider": provider}}


NODES = [
    node(1, "alice-laptop", "alice", "alice@example.com"),
    node(2, "bob-phone", "bob", "bob@example.com"),
    node(3, "router", "tagged-devices", "", provider="", tags=["tag:router"]),
    node(4, "dave-server", "dave", "dave@example.com", provider=""),
]

state = pathlib.Path(sys.argv[1])


def token_for(path):
    return AUTHENTIK_TOKEN if path.startswith("/api/v3/") else HEADSCALE_KEY


def memberships(email):
    return [f"pk-{name}" for name, members in GROUPS.items() if any(m["email"] == email for m in members)]


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        url = urlsplit(self.path)
        query = {k: v[0] for k, v in parse_qs(url.query).items()}
        if not self.authorized():
            self.reply(401, {"error": "unauthorized"})
        elif url.path == "/api/v3/core/groups/":
            self.page([{"pk": f"pk-{name}", "name": name} for name in GROUPS])
        elif url.path == "/api/v3/core/users/":
            members = GROUPS.get(query.get("groups_by_name"), [])
            self.page([dict(m, groups=memberships(m["email"])) for m in members
                       if m["is_active"] or query.get("is_active") != "true"])
        elif url.path == "/api/v1/user":
            self.reply(200, {"users": HEADSCALE_USERS})
        elif url.path == "/api/v1/node":
            self.reply(200, {"nodes": NODES})
        elif url.path == "/api/v1/policy":
            self.reply(200, {"policy": (state / "policy").read_text()})
        else:
            self.reply(404, {"error": "not found"})

    def do_POST(self):
        expire = re.fullmatch(r"/api/v1/node/(\d+)/expire", self.path)
        nodes = [n for n in NODES if expire and n["id"] == expire[1]]
        if not self.authorized():
            return self.reply(401, {"error": "unauthorized"})
        if not nodes:
            return self.reply(404, {"error": "not found"})
        nodes[0]["expiry"] = datetime.now(timezone.utc).isoformat()
        with open(state / "expired", "a") as expired:
            expired.write(nodes[0]["id"] + "\n")
        self.reply(200, {"node": nodes[0]})

    def do_PUT(self):
        if not self.authorized():
            return self.reply(401, {"error": "unauthorized"})
        if self.path != "/api/v1/policy":
            return self.reply(404, {"error": "not found"})
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        (state / "policy").write_text(body["policy"])
        writes = state / "writes"
        writes.write_text(str(int(writes.read_text()) + 1 if writes.exists() else 1))
        self.reply(200, body)

    def authorized(self):
        return self.headers.get("Authorization") == f"Bearer {token_for(self.path)}"

    def page(self, results):
        self.reply(200, {"results": results, "pagination": {"next": 0}})

    def reply(self, status, body):
        data = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, *args):
        pass


server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
(state / "port").write_text(str(server.server_port))
server.serve_forever()
