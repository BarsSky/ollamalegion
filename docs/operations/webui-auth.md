# WebUI sign-in: who sets the username and password, and where

Date: 2026-11-02. Reason: after moving the WebUI image to another machine and
running the container with new `-e` values, sign-in stopped working "for no clear reason".

## Short answer

**The username and password belong to the BALANCER, not to the WebUI container.**

- The WebUI is static files (nginx) plus a proxy: it serves pages and proxies
  `/api/...` to the balancer. It has no users of its own; `LB_ADMIN_USER` /
  `LB_ADMIN_PASSWORD` in its environment are **not read**.
- Password verification and session-cookie issuance live in the balancer
  (`internal/api/auth_session.go`), and users are stored in
  `/app/data/users.json` (variable `LB_USERS_FILE`) on the
  **`ol-balancer-data`** volume.

Hence the rule: set new username/password on the **balancer**; the WebUI only needs
the balancer address and the API token.

## What to set for whom

| Variable | Who reads it | What it does |
| --- | --- | --- |
| `LB_ADMIN_USER`, `LB_ADMIN_PASSWORD` | **balancer** | first administrator; with `LB_ADMIN_ENV_SYNC=1` (default) it also overrides the password in an existing `users.json` |
| `LB_ADMIN_ENV_SYNC` | **balancer** | `1` (default) — env wins over the file; `0` — do not touch existing users (then a new password from env will NOT apply) |
| `LB_USERS_FILE`, `LB_SESSIONS_FILE` | **balancer** | paths; in compose these are `/app/data/users.json` and `/app/data/sessions.json` on the `ol-balancer-data` volume |
| `CPPWORKER_API_TOKEN` | all | shared API token (break-glass sign-in and internal calls; reaches the WebUI as `API_TOKEN`) |
| `LB_API_URL` | **WebUI** | balancer address, `http://<host>:18081`. R391: now actually read (compose used to pass it while the entrypoint ignored it) |
| `API_HOST`, `API_PORT` | **WebUI** | the same address in parts; default `loadbalancer:18081` — the compose-network name |
| `API_TOKEN` (or `WEBUI_API_TOKEN`, `LB_API_TOKEN`, `BALANCER_API_TOKEN`) | **WebUI** | token the entrypoint uses to probe access and the UI offers for break-glass sign-in |

## Scenarios

### A. Compose stack (normal)

`deployments/.env`:
```
LB_ADMIN_USER=skyadmin
LB_ADMIN_PASSWORD=...
CPPWORKER_API_TOKEN=...
```
The balancer creates `/app/data/users.json` on the `ol-balancer-data` volume; the
WebUI receives `LB_API_URL=http://loadbalancer:18081` inside the compose network.
Nothing else needs to be created.

### B. Moving to another machine (`docker run`, without the compose network)

The name `loadbalancer` does not resolve in a foreign network — the WebUI proxied
into the void, and the sign-in screen could not get a response for any password.
Two containers are needed:

```
# 1) balancer — it also stores the credentials
docker run -d --name balancer \
  -p 18081:18081 -p 18080:18080 \
  -v ol-balancer-data:/app/data \
  -e LB_ADMIN_USER=admin -e LB_ADMIN_PASSWORD='new-password' \
  -e CPPWORKER_API_TOKEN='<token>' \
  ollama-legion/balancer:<tag>

# 2) WebUI — only the balancer address + token
docker run -d --name webui -p 18083:80 \
  -e LB_API_URL=http://<balancer-host>:18081 \
  -e API_TOKEN='<same token as CPPWORKER_API_TOKEN>' \
  ollama-legion/webui:<tag>
```

The volume `-v ol-balancer-data:/app/data` is **mandatory**: without it `users.json`
is created inside the container and disappears on recreation — "the password worked
once and then stopped".

### C. Image moved together with an old volume/file

If `users.json` came from an old machine, it contains the old password. By default
`LB_ADMIN_ENV_SYNC=1`, so **the balancer's env password overwrites the file** at
startup (and invalidates old sessions — they belong to the old password). The
balancer log shows this with the `auth bootstrap` line (below).

If `LB_ADMIN_ENV_SYNC=0`, the file wins: change the password via the WebUI
(if you can sign in) or delete `users.json` and restart the balancer.

## Diagnostics

The **balancer** writes one line at startup — read that:

```
auth bootstrap {"source":"env","env_applied":true,"users":1,
 "path":"/app/data/users.json","writable":true,"persisted":true,"reason":""}
```

- `source=env` — admin created from env; `env+file` — env applied to the file;
  `file` — taken from the file (env not set or `ENV_SYNC=0`);
- `persisted=false` — the file could not be written (volume not mounted/read-only):
  the password lives **only in memory** and will be lost on recreation;
- sign-in error `503 no users configured: set LB_ADMIN_USER/LB_ADMIN_PASSWORD for
  the BALANCER (not the webui container)` — there are no credentials at all: set
  them on the balancer.

At startup the **WebUI** (R391) probes connectivity to the balancer and warns honestly:

```
WARNING: WebUI cannot see balancer http://loadbalancer:18081
  ... 1) container is running outside the compose network ... 2) balancer is not running
  Fix: -e LB_API_URL=http://<balancer-host>:18081
  The administrator account is set ON THE BALANCER: -e LB_ADMIN_USER=...
```

Quick manual check:

```
curl -s -o /dev/null -w '%{http_code}\n' http://<balancer>:18081/api/v1/ping   # 200
curl -s -X POST http://<balancer>:18081/api/v1/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"..."}'                                  # 200 + cookie
```

Codes: `401` — wrong password; `403` — wrong user/no permission; `502` —
WebUI cannot see the balancer; `503` with text about `LB_ADMIN_*` — no credentials.

## Procedure "I want to change the password"

1. Balancer: `LB_ADMIN_USER=<new or the same>`, `LB_ADMIN_PASSWORD=<new>`
   (and `LB_ADMIN_ENV_SYNC` must not be `0`).
2. Recreate the balancer container (not just restart the process — recreate,
   so env is definitely picked up).
3. Check the `auth bootstrap` line: `env_applied=true`.
4. Old sessions are invalidated automatically — sign in again.

The WebUI is not touched at all.
