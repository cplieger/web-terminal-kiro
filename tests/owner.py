"""Makes the first owner of an app in a container, with an authenticator app, and prints an API
key that may do everything: python3 -I tests/owner.py <container>

The calls go through curl in the container, so the container needs no network."""

import base64, hashlib, hmac, json, re, secrets, struct, subprocess, sys, time

HERE = "https://127.0.0.1:9848"
RIGHTS = ["view", "screen", "tabs", "commands", "settings"]
container = sys.argv[1]
cookies: dict[str, str] = {}
account = ""


def run(*command: str, given: str = "") -> str:
    done = subprocess.run(["docker", "exec", "-i", container, *command], input=given, capture_output=True, text=True)
    if done.returncode != 0:
        sys.exit(f"FAIL: {command[0]} ends with {done.returncode}: {done.stderr.strip()[-400:]}")
    return done.stdout


def call(path: str, body: dict | None = None) -> dict:
    """A call as the page of the app makes it. Its body goes in on stdin, as it can hold a secret."""
    global account
    head = {"Origin": HERE, "Sec-Fetch-Site": "same-origin", "Content-Type": "application/json"}
    head |= {"Cookie": "; ".join(f"{k}={v}" for k, v in cookies.items())} if cookies else {}
    head |= {"Account-Expect": account} if account else {}
    lines = [f'url = "{HERE}{path}"', *(f"header = {json.dumps(f'{k}: {v}')}" for k, v in head.items())]
    lines += [f"data-raw = {json.dumps(json.dumps(body))}"] if body is not None else []
    answer = run("curl", "-sSik", "--max-time", "10", "-K", "-", given="\n".join(lines))
    top, _, text = answer.partition("\n\n")
    status = int(top.split()[1])
    for name, value in re.findall(r"(?im)^set-cookie: ([^=]+)=([^;\n]*)", top):
        cookies[name] = value
    hint = re.search(r"(?im)^account-hint: (\S+)", top)
    account = hint[1] if hint and hint[1] != '""' else account
    if status >= 400:
        sys.exit(f"FAIL: {path} answers {status} {text[:300]}")
    return json.loads(text or "{}")


def code_of(text: str) -> str:
    """What an authenticator app shows for this key now."""
    text = text.replace(" ", "")
    key = base64.b32decode(text + "=" * (-len(text) % 8))
    mac = hmac.new(key, struct.pack(">Q", int(time.time()) // 30), hashlib.sha1).digest()
    at = mac[-1] & 15
    return f"{(struct.unpack('>I', mac[at : at + 4])[0] & 0x7FFFFFFF) % 1_000_000:06}"


token = run("web-terminal-kiro", "admin", "setup-token").strip()
owner = {"token": token, "username": "owner@example.org", "password": secrets.token_urlsafe(24)}
ticket = {"ticket": call("/api/auth/setup/password", owner)["pending"]["ticket"]}
call("/api/auth/pending/totp/finish", ticket | {"code": code_of(call("/api/auth/pending/totp/begin", ticket)["text"])})
call("/api/auth/me")
print(call("/api/auth/apikeys", {"label": "the image test", "rights": RIGHTS})["key"])
