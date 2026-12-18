#!/usr/bin/env python3
"""Fake Authentik and Headscale APIs for tests/smoke.sh.

Usage: fake_api.py STATE_DIR

Listens on a free port on 127.0.0.1 and writes it to STATE_DIR/port. Serves the policy in
STATE_DIR/policy and saves every policy written to it there, counting writes in
STATE_DIR/writes. Appends the ID of every node it expires to STATE_DIR/expired, and of every pre-auth
key to STATE_DIR/expired_keys.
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
ISSUER = "https://sso.test"
GROUPS = {
    "headscale-ops": [{"username": "carol", "is_active": True}, {"username": "frank", "is_active": True}],
    "headscale-admins": [{"username": "alice", "is_active": True}, {"username": "bob", "is_active": False}],
    "headscale-dev": [{"username": "bob", "is_active": True}],
    "headscale": [{"username": "alice", "is_active": True}, {"username": "carol", "is_active": True}],
}


def user(name, provider="oidc"):
    provider_id = f"{ISSUER}/{name}-uid" if provider == "oidc" else ""
    return {"name": name, "email": f"{name}@example.com", "provider": provider, "providerId": provider_id}


def node(node_id, name, owner, tags=()):
    return {"id": str(node_id), "givenName": name, "expiry": None, "tags": list(tags), "user": owner}


NODES = [
    node(1, "alice-laptop", user("alice")),
    node(2, "bob-phone", user("bob")),
    node(3, "router", user("tagged-devices", provider=""), tags=["tag:router"]),
    node(4, "dave-server", user("dave", provider="cli")),
]

USERS = [user("alice"), user("bob"), user("carol"), user("dave", provider="cli")]


def key(key_id, owner, tags=()):
    return {"id": str(key_id), "user": owner, "reusable": True, "used": False, "expiration": None, "aclTags": list(tags)}


KEYS = [
    key(1, user("bob")),
    key(2, user("alice")),
    key(3, user("bob"), tags=["tag:router"]),
    key(4, user("dave", provider="cli")),
]

state = pathlib.Path(sys.argv[1])


def token_for(path):
    return AUTHENTIK_TOKEN if path.startswith("/api/v3/") else HEADSCALE_KEY


def group(name, with_users):
    users = [dict(m, uid=f"{m['username']}-uid", email=f"{m['username']}@example.com") for m in GROUPS[name]]
    return {"pk": f"pk-{name}", "name": name, "parents": [], "users_obj": users if with_users else None}


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        url = urlsplit(self.path)
        query = {k: v[0] for k, v in parse_qs(url.query).items()}
        if not self.authorized():
            self.reply(401, {"error": "unauthorized"})
        elif url.path == "/api/v3/core/groups/":
            self.page([group(name, query.get("include_users") == "true") for name in GROUPS])
        elif url.path == "/api/v1/node":
            self.reply(200, {"nodes": NODES})
        elif url.path == "/api/v1/preauthkey":
            self.reply(200, {"preAuthKeys": KEYS})
        elif url.path == "/api/v1/user":
            self.reply(200, {"users": USERS})
        elif url.path == "/api/v1/policy":
            self.reply(200, {"policy": (state / "policy").read_text()})
        else:
            self.reply(404, {"error": "not found"})

    def do_POST(self):
        if not self.authorized():
            return self.reply(401, {"error": "unauthorized"})
        now = datetime.now(timezone.utc).isoformat()
        if self.path == "/api/v1/preauthkey/expire":
            key_id = json.loads(self.rfile.read(int(self.headers["Content-Length"])))["id"]
            keys = [k for k in KEYS if k["id"] == key_id]
            if not keys:
                return self.reply(404, {"error": "not found"})
            keys[0]["expiration"] = now
            with open(state / "expired_keys", "a") as expired:
                expired.write(key_id + "\n")
            return self.reply(200, {})
        expire = re.fullmatch(r"/api/v1/node/(\d+)/expire", self.path)
        nodes = [n for n in NODES if expire and n["id"] == expire[1]]
        if not nodes:
            return self.reply(404, {"error": "not found"})
        nodes[0]["expiry"] = now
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
        self.reply(200, {"results": results, "pagination": {"next": 0, "count": len(results)}})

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
