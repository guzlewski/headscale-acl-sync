# headscale-acl-sync: architecture

For anyone who changes or reviews the code. `README.md` is the user-facing documentation; this file
states what the code must do, why it is built this way, which trade-offs are deliberate, and which
assumptions about Authentik and Headscale are not verified by tests.

## 1. Purpose and scope

A single long-running process that makes Authentik the source of truth for two things in Headscale:

1. **Policy groups.** Every Authentik group named `<GROUP_PREFIX><X>` (default prefix `headscale-`)
   becomes the policy group `group:<X>`, listing the group's active, direct members.
2. **Access.** Every device (node) and every usable pre-auth key of an OIDC user who is not an active
   member of `ACCESS_GROUP` (or of one of its child groups) is expired, so the device disconnects and
   the key can't add devices.

Non-goals: it never creates or deletes Headscale users, nodes or pre-auth keys, never edits anything in
the policy except the `groups` section (but it reformats the whole policy), never writes to Authentik,
and opens no ports.

## 2. Deployment and load assumptions

- One container per Headscale instance, next to Authentik and Headscale on a Docker network. One
  replica; no coordination between instances is implemented or needed.
- Self-hosted scale: tens of users, tens of groups, tens to hundreds of nodes and keys. One sync every
  `SYNC_INTERVAL` (default 5 minutes, minimum 30 seconds), every 30 seconds until the first one succeeds,
  strictly sequential, no goroutines.
- Trusted upstreams: Authentik and Headscale are the operator's own services. Their responses are
  bounded (size, time) and sanity-checked, but not treated as hostile.
- Hardened runtime: `FROM scratch`, user `65534:65534`, read-only root filesystem, no capabilities,
  `no-new-privileges`. The only writable path used is `/dev/shm` (per-container tmpfs).

## 3. Layout and dependencies

```text
cmd/acl-sync/
  main.go       entry point, run loop, heartbeat, `healthcheck` subcommand
  config.go     environment parsing and validation, secret files
  sync.go       syncer, the order of one sync, group sync, provider IDs
  access.go     the snapshot a sync reads, the trust check, expiring nodes and pre-auth keys
internal/api        JSON-over-HTTP client: bearer token, no redirects, size limits
internal/authentik  Authentik API v3: one paginated read of all groups with their members, and pure
                    functions that pick the prefix groups and an access group's subtree
internal/headscale  Headscale API v1: nodes, users, pre-auth keys, expiry, policy get/set
internal/policy     pure HuJSON transformation of the policy's groups section
tests/smoke.sh      end-to-end tests of the built image against tests/fake_api.py
```

Dependency direction: `cmd/acl-sync` → `authentik`, `headscale`, `policy`; `authentik`, `headscale`
→ `api`. `policy` has no I/O. The only third-party module is `github.com/tailscale/hujson`.

`cmd/acl-sync` depends on two small interfaces (`authentikAPI`, `headscaleAPI`) so tests can use
in-memory fakes; each has one production implementation, deliberately.

## 4. One sync, step by step

`run` loads the configuration, logs it (without secrets), then loops forever:
`syncOnce(context.Background(), …)`, then `time.Sleep(wait(…))`: `SYNC_INTERVAL`, or 30 seconds
until the first sync has succeeded. SIGTERM uses Go's default
behaviour (immediate exit, code 143); there is no signal handling by design.

`syncer.sync` runs:

1. **`read`** takes the snapshot that both jobs work from, in this order: Headscale's nodes, pre-auth
   keys and users, then every Authentik group with its members, in one paginated read. Headscale is read
   first, so a user who joins the access group and signs in between the reads isn't cut off. The members
   of `ACCESS_GROUP` and its subgroups become the set of allowed provider IDs, `<issuer>/<member UID>`.
2. **Trust check (`memberSignedIn`).** If Headscale has any user with `provider == "oidc"`, at least one
   of them must have an allowed provider ID. A match proves both `OIDC_ISSUER` (and the subject mode)
   and the access group right. An empty group, a wrong issuer, another subject mode, or a token whose
   lists come back empty match nobody. With no OIDC users yet there is nothing to prove and nobody to
   cut off, so the check passes.
3. **If any read fails or the check fails, return `refusing to sync: …` and change nothing**: no node
   or key is expired and the policy isn't written. The same causes that make the access group
   untrustworthy would produce wrong groups (a wrong issuer writes provider IDs that match nobody).
4. **`cutOff`** expires every revocable pre-auth key, then every expirable node (keys first, so an
   expired node can't register again with a key in between). Each expiry goes through `expire`: skipped
   in a dry run, logged only after it succeeded (or in a dry run). A failure doesn't stop the others;
   errors are joined.
5. **`syncGroups`** runs whether or not step 4 failed, so groups never depend on a node failing to
   expire, and expiry never depends on the policy:
   1. Pick the Authentik groups with the prefix from the snapshot, keyed by the name without the prefix.
   2. Read the current policy from Headscale. It is read last, right before the write, to keep the
      lost-update window short (Headscale has no compare-and-swap).
   3. Build the wanted groups (`policyGroups`) and rewrite the policy (`policy.SetGroups`).
   4. If the result differs from the current policy and it's not a dry run, write it.
   5. Log one line per group whose *membership* changed, only after a successful write (or in dry run).
6. Errors from steps 4 and 5 are joined. `syncOnce` logs `sync failed` with the error, or, on success,
   writes the heartbeat file.

## 5. Group sync specification

### Mapping

- `authentik.GroupMembers` selects groups with `strings.CutPrefix` (case-sensitive) and keys their
  members by the rest of the name, `suffix`. Authentik group `<prefix><suffix>` → `group:<suffix>`.
- `suffix` must match `^[A-Za-z0-9._-]+$` (`policy.ValidGroupName`, the single source of the rule).
  Otherwise the group is skipped with the warning `skipping Authentik group: invalid policy group name
  after the prefix group=<full name>`. An empty suffix (a group named exactly the prefix) is skipped the
  same way.
- With the default prefix, a group named `headscale` (no dash) is not synced and can serve as
  `ACCESS_GROUP` or a parent group.
- Members: **active, direct** members only (child groups don't count for policy groups, unlike the
  access group).
  A member who isn't in the access group (`snapshot.allowed`, subgroups included) is left out, so a user
  who signs in again where sign-in isn't restricted lands in no group. Each one is logged with the warning
  `skipping Authentik group member: not in the access group group=<full name> member=<label>`.

### Member references

- Reference: `<issuer>/<authentik uid>@`. The issuer is `OIDC_ISSUER` with the trailing slash removed;
  Headscale v0.29.8 builds `providerId` as `CleanIdentifier(TrimSuffix(iss, "/") + "/" + sub)`, which
  matches for every issuer Authentik issues. The trailing `@` is required by Headscale in a user
  reference and stripped before matching.
- Provider IDs are matched by Headscale before emails and usernames, and only Authentik can issue them,
  so nobody can claim a member's place by choosing an email or username (Headscale forbids `/` and `:`
  in names and requires valid emails). A member who has never signed in is listed already and gets
  their groups at first sign-in.
- Each reference gets a trailing line comment with the member's email, or username if there is no
  email. Comments are informational only (Headscale ignores them) and are used for log labels.

### Policy rewrite (`policy.SetGroups`)

Input: the policy text, wanted groups, comments by reference. Output: new policy text, membership
changes.

- Parse as HuJSON. Errors:
  - unparsable or empty → `parsing the policy (is one loaded?)`;
  - root not an object → error;
  - more than one `groups` key → error (Headscale might read the other one);
  - a key that Headscale would also read as `groups` but spelled differently → `the policy has the key
    %q; rename it to "groups"`. Headscale matches top-level keys like go-json-experiment's
    case-insensitive mode: `strings.EqualFold` after dropping `-` and `_` (`keyDelimiters`).
- Missing `groups` key → inserted as the first key.
- The whole section is regenerated. Every group already in the section but not wanted is kept with
  `[]`, so ACL rules that reference it stay valid and match nobody. Groups are sorted by name; members
  are sorted and deduplicated (`normalized`), one per line, each followed by its comment.
- A group whose value isn't a list keeps its key with `[]`; comments and non-string elements inside the
  section are dropped. A non-object section counts as empty.
- The whole document is then formatted with `hujson.Format` (tabs, LF, trailing commas). Comments and
  key order outside the section are kept. Layout is deliberately **not** preserved.
- Must be idempotent: applying the same groups to the output yields the same text and no changes.
  Nothing is written when the text is unchanged.

### Comment safety

- A comment matching `^[A-Za-z0-9@._+ -]+$` is written as is; anything else is written with
  `strconv.QuoteToASCII`, so a newline, `/`, or a Unicode control character in an email or username
  can't end the line comment and inject policy.
- When reading old comments, a quoted comment is unquoted, so labels round-trip.
- Old comments are read from the element's trailing line comment (hujson stores it in the next
  element's `BeforeExtra`, or the array's `AfterExtra` for the last element).

### Change reporting

- A change is reported only if the normalized membership differs. Comment-only or formatting updates
  are written silently.
- Labels: `From` uses the old comments, `To` the new ones; a reference without a comment is shown as is.

## 6. Cutting off access

- **Nodes (`expirable`):** `len(tags) == 0 && user.provider == "oidc" && !allowed[user.providerId] &&
  !expired(now)`. `Node.Expired(now)`: nil or zero expiry means no expiry (as in Headscale); otherwise
  expired when `expiry <= now`. Already-expired nodes are skipped, so a node is not expired again each
  sync.
- **Pre-auth keys (`revocable`):** `len(aclTags) == 0 && user != nil && user.provider == "oidc" &&
  !allowed[user.providerId] && usable(now)`. `PreAuthKey.Usable(now)` follows Headscale's registration
  checks: reusable or unused, and expiration nil or after `now`. Unlike a node's, a zero expiration has
  passed. Expiring a key only sets its expiration to now; registered nodes are untouched.
- `now` is read once per sync.
- Never expired: tagged nodes and tagged keys (they belong to their tags, not to the user who added them;
  a key with tags creates tagged nodes), and nodes and keys of users created with
  `headscale users create` (provider not `oidc`).
- Access group membership: `MembersWithSubgroups` walks child groups through each group's `parents`
  PKs (several parents allowed, cycles stop via a seen set), name matched exactly and case-sensitively.
  A missing group is an error (unlike `GroupMembers`), because its caller acts on everyone who isn't a
  member.
- What this means for operators, such as the sign-in requirement from the trust check, signing in again
  after expiry, and new pre-auth keys after regaining access, is in the README's
  [Cut off users who lose access](README.md#cut-off-users-who-lose-access) section.

## 7. Failure semantics

The README's [Behavior](README.md#behavior) section lists each failure and what users see. In terms
of section 4:

- A failure in step 1 or 2 changes nothing: no node or key is expired and the policy isn't written.
- After that, steps 4 and 5 don't stop each other, and a failure in either fails the sync.
- The heartbeat is written only after a fully successful sync; see section 10.
- Emptying every prefix group is a valid state, not an error (section 13).

## 8. External API contracts

### HTTP client (`internal/api`)

- `Authorization: Bearer <token>` on every request; `Content-Type: application/json` only with a body.
  `Post` and `Put` send their body as JSON; `Post` with a nil body sends none.
- Redirects are never followed (`http.ErrUseLastResponse`): a 3xx becomes an error, so the token can't
  be sent anywhere else.
- Timeout 30 s per request (`http.Client.Timeout`, covers the body). Response bodies are limited to
  16 MiB (`http.MaxBytesReader`); error messages include method, redacted URL, status and at most
  512 bytes of the body.
- Any non-2xx status is an error.

### Authentik (`<AUTHENTIK_URL>/api/v3/`)

- `GET core/groups/?include_users=true&page_size=100&page=N` →
  `results[]: {pk, name, parents[], users_obj[]: {uid, username, email, is_active, …}}`. `users_obj` holds
  the direct members, and member lists aren't paginated. It isn't filtered by the token's user
  permissions. Only active users count.
- Pagination (groups only): `pagination.next` (0 = last page) and `pagination.count`. A `next` that
  doesn't increase is an error (loop). After the last page, the number of groups must equal page 1's
  `count`, otherwise the list changed while it was read and the read fails.
- A group whose `users_obj` is null or absent fails the read: if Authentik stopped sending members (a
  changed default or a renamed parameter), every group would otherwise look empty.
- Service account needs only the global permission **Can view group**.

### Headscale (`<HEADSCALE_URL>/api/v1/`)

- `GET node` → `nodes[]: {id (string uint64), givenName, tags[], expiry (RFC 3339 or null),
  user: {name, email, provider, providerId}}`.
- `POST node/<id>/expire` (no body).
- `GET user` → `users[]: {name, email, provider, providerId, …}`.
- `GET preauthkey` → `preAuthKeys[]: {id (string uint64), user (nested user, absent for tag-only keys),
  reusable, used, expiration (RFC 3339 or absent), aclTags[], key (masked), …}`. Lists every key.
- `POST preauthkey/expire` with `{"id": "<id>"}`.
- `GET policy` → `{policy}`; `PUT policy` with `{"policy": "<text>"}`. Requires
  `policy.mode: database`.

### Checked against upstream source

- **Headscale v0.29.8 tag** (`hscontrol/policy/v2/types.go`, `hscontrol/types/users.go`,
  `hscontrol/types/node.go`, `hscontrol/types/preauth_key.go`, `hscontrol/db/preauth_keys.go`,
  `hscontrol/state/state.go`, `hscontrol/grpcv1.go`, `proto/headscale/v1/*.proto`):
  - a user reference ending in `@` is matched by provider ID first (after stripping the `@`), then by
    email, then by name, all exact; a reference that matches no user matches no nodes and doesn't
    invalidate the policy; one that matches several users makes `SetPolicy` reject the policy;
  - group names are case-sensitive (exact map lookups; only the `group:` prefix is validated);
  - top-level keys are matched case-insensitively with `json.MatchCaseInsensitiveNames`, which in
    `github.com/go-json-experiment/json` (imported by `hscontrol/policy/v2/types.go`, whose folding
    rule matches `encoding/json/v2` in Go 1.27.5, `v2/fold.go`) also ignores `-` and `_`;
  - OIDC users have `provider = "oidc"`; tagged nodes are reported with the tagged-devices user;
  - the REST gateway uses default protojson names (camelCase); `ExpirePreAuthKey` takes only `id`,
    sets the expiration to now, doesn't touch nodes, and doesn't fail for an already-expired key; a
    pre-auth key is rejected when its expiration is non-nil and before now.
- **Authentik `version-2025.12`, and `version-2026.11` by a later review** (`core/api/groups.py`, `api/pagination.py`, `rbac/filters.py`,
  `core/models.py`, `tenants/models.py`): group names are unique; `parents` is always serialized;
  `users_obj` (`PartialUserSerializer`: pk, username, name, is_active, last_login, email, attributes,
  uid) is the group's direct members, sent when `include_users` is true (its default),
  null otherwise; groups are ordered by name; the page size is capped by the tenant's
  `pagination_max_page_size` (default 100); without the global view permission and with no object
  permissions the list answers 403; with object permissions on some groups only, it returns a partial
  list. With the default subject mode, the ID token's `sub` is the user's `uid`
  (`providers/oauth2/id_token.py` in 2026.11).

### Assumptions not verified

- Whether the gateway writes an unset field as absent or `null`; the client treats both alike.
- A review of `hscontrol/grpcv1.go` in v0.29.8 found that `SetPolicy` applies the policy in memory
  before it verifies SSH rules. If that check fails, nothing is stored, but the new policy may stay live
  until the next reload or restart, so "the previous policy stays active" may not hold for that one
  path. Policy `tests` are evaluated before the write, and a failing one rejects it.
- With object permissions on some groups only, a child group of the access group that the token can't
  see leaves its members out; the trust check catches that only if no member left in has signed in.
  Member lists themselves are complete, because `users_obj` isn't filtered by user permissions.

## 9. Configuration

The README's [Configuration](README.md#configuration) table lists the variables and defaults. The
validation behind it:

- Every invalid setting is reported at once (`errors.Join`), logged as `invalid configuration: …`, and
  the process exits 1. Secrets come only from files, never from the environment.
- URLs must be `http` or `https` with a host, no user info, no query and no fragment (a query would be logged; in the issuer it could never match). URL errors never repeat the value
  (`parseBaseURL`): a rejected URL may hold credentials, and the user-info check runs before the others.
- `OIDC_ISSUER` follows the same URL rules and loses its trailing slash, as Headscale's provider IDs do.
- A secret file must exist and be non-empty after trimming whitespace.
- `SYNC_INTERVAL` is a Go duration of at least `30s`; `DRY_RUN` is parsed with `strconv.ParseBool`.

## 10. Health check

The README's [Health check](README.md#health-check) section gives the resulting Docker status and its
timing. The mechanism:

- After each fully successful sync, the process writes `/dev/shm/acl-sync.healthy` (mode 0600), a
  tmpfs that stays writable in a read-only container.
- `acl-sync healthcheck` exits 1 when the file is missing or older than 3 × `SYNC_INTERVAL`, or when
  `SYNC_INTERVAL` is invalid. It reads only `SYNC_INTERVAL`, not the rest of the configuration.
- The image's `HEALTHCHECK`: interval 1 min, timeout 5 s, start period 2 min with probes every 2 s,
  Docker's default 3 retries.

## 11. Logging

`log/slog` text handler on stderr. The README's [Logs](README.md#logs) section shows the lines users
read. Their messages and keys are an interface: the README and the smoke tests match them. Not shown
there: `started` with the commit the image was built from (`revision`, empty without the `REVISION` build
arg) and the non-secret configuration, `invalid configuration: …` before exit 1, and
`writing heartbeat err=…`.

## 12. Security model and invariants

Must hold; each is covered by a test.

1. Tokens are sent only to the configured hosts: no redirects, URLs with credentials rejected.
2. Secrets never come from the environment or appear in logs (config test for URL errors; smoke test
   on the logs of a live and a denied container).
3. A policy member can only be a provider ID derived from an Authentik UID; group names are validated;
   every group name and member is written as an escaped JSON string; comments can't break out of the
   line.
4. A group without its member list fails the read instead of counting as empty; inactive members don't
   count.
5. A list that changed while it was paginated, or a pagination loop (to the same or an earlier page),
   fails the read.
6. Nothing is expired and nothing is written when who has access can't be read or trusted (section 4).
7. Tagged and non-OIDC nodes and pre-auth keys are never expired.
8. Dry run never writes or expires.
9. Nothing is logged as changed unless the change was made (or it's a dry run).
10. `SetGroups` is idempotent, and an unchanged policy isn't written.
11. Image: scratch, only the static binary (root-owned) and CA certificates, runs as `65534:65534`,
    no shell (smoke tests).

## 13. Deliberate trade-offs

- **Lost update:** an edit to the policy between the read and the write is overwritten; Headscale has
  no conditional write. Mitigated by reading the policy last.
- **Whole policy is reformatted** with `hujson.Format`; byte-for-byte layout preservation was dropped
  on purpose.
- **Expiry runs even when the group sync fails**; neither job runs when the access check fails.
- **No guard on emptying groups:** removing everyone from the prefix groups empties them. It's a valid
  state the tool can't tell from a mistake.
- **A wrong `OIDC_ISSUER` before anyone signed in isn't caught**, and neither is `ACCESS_GROUP` set to
  another existing group; the README tells operators to check the dry run.
- **The trust check needs a member to have signed in** once any OIDC user exists; the sync fails closed
  otherwise.
- **Tagged pre-auth keys are never expired**, like tagged nodes; the README tells operators to give them
  only to admins.
- **Direct members** for policy groups, **subgroups included** for the access group (matches
  Authentik's group bindings).
- **Efficiency:** every group with its members and all pre-auth keys are read each sync; error response bodies aren't drained. Irrelevant at the
  expected load.
- **Pagination race above one page of groups:** a group removed from a read page plus one added on a
  later page between two requests keeps the count equal and skips one group. Needs more than 100 Authentik
  groups. Member lists aren't paginated, so they can't race.
- **No signal handling, no graceful shutdown**: expiry is idempotent and the policy is written in a
  single request, so a sync cut short is completed by the next one.
- **Interfaces with one implementation** in `cmd/acl-sync` exist for the test fakes.
- **Unattended updates:** Renovate automerges non-major updates and security fixes, and every merged
  change to the image is released as `latest` without a manual approval. The owner chose this on
  2026-12-18.
- **Release builds reuse the GitHub Actions cache** written by `master` builds; building releases
  without cache is deferred.

## 14. Testing

- Unit tests per package, standard library only, table-driven where it helps. HTTP clients are tested
  against `httptest` servers. `cmd/acl-sync` uses in-memory fakes (`helpers_test.go`); `fakeAuthentik`
  builds the prefix groups and the access group from member lists. The Authentik HTTP fake serves two
  groups per page, to exercise pagination, and sends members only when `include_users=true` is asked
  for.
- Smoke tests (`tests/smoke.sh IMAGE`, needs Docker on Linux for host networking, and Python 3) run the
  hardened image against `tests/fake_api.py`: image contents and config, refusal without configuration,
  dry run, wrong issuer (nothing expired or written), live sync (exact policy text, logs, only the right
  node and pre-auth key expired, no secret in the logs), SIGTERM exit code, an idempotent second run, a
  missing access group, and a wrong token. Containers carry a per-run label and are removed by it.
- The commands are in the README's [Development](README.md#development) section; CI runs the same.
  With Podman instead of Docker: build with `podman build --format docker` (otherwise `HEALTHCHECK` is
  dropped and the image check fails), and put a `docker` wrapper that execs `podman` on `PATH`. Without
  a local Go toolchain, run `go`/`golangci-lint` in the `golang:<go.mod version>-alpine` and
  `golangci/golangci-lint:<version from ci.yml>-alpine` images.

## 15. Build, CI and release

- **Dockerfile:** cross-compiles on `$BUILDPLATFORM` with a digest-pinned `golang:*-alpine` image,
  `CGO_ENABLED=0`, `-trimpath -buildvcs=false -ldflags="-s -w -buildid= -X main.revision=$REVISION"`,
  `go mod verify`; runtime
  stage `FROM scratch` with the CA bundle, `USER 65534:65534`, `HEALTHCHECK`, `ENTRYPOINT ["/acl-sync"]`.
  `.dockerignore` is an allowlist (`go.mod`, `go.sum`, `cmd`, `internal`, minus tests and testdata).
- **CI (`.github/workflows/ci.yml`):** `test` (race), `lint` (golangci-lint, `go mod tidy -diff`,
  govulncheck), `build` (buildx, `linux/amd64` and `linux/arm64`, OCI archive, unsigned BuildKit
  provenance `mode=max`), `smoke` on native amd64 and arm64 runners, `release` on `master` only,
  `cleanup` of old untagged images. Workflow permissions default to none; each job asks for the least it
  needs; checkout never persists credentials; all actions pinned by commit SHA.
- **Release:** on push to `master`, only when an input of the image changed since the last tag
  (Dockerfile, `.dockerignore`, or what it lets in): next patch version, the tested OCI archive pushed
  with `skopeo` as `<version>` and `latest`, GitHub release with generated notes. Manual runs pick patch,
  minor or major. A rerun of an older commit can't release over a newer tag.
- **Weekly** govulncheck (`vulncheck.yml`).
- **Renovate:** `config:best-practices` plus `customManagers:githubActionsVersions`, which updates the
  `*_VERSION` env lines marked `# renovate:` (golangci-lint, govulncheck, buildx); non-major updates
  automerged after 3 days, security fixes immediately; Go in `go.mod` and the builder image updated
  together; BuildKit image tracked by a custom regex manager.
- **Lint:** golangci-lint v2 with `bodyclose`, `errorlint`, `gocritic`, `gosec`, `misspell`,
  `nolintlint`, `perfsprint`, `revive` (default rules, `exported` off), `unconvert`, `unparam`,
  `usestdlibvars`; `goimports` formatter. By convention (not enforced by config), each `//nolint`
  names the rule and the reason.

## 16. Conventions

- Priorities: correct, safe, holds under the expected load, tested, fast, lean.
- Short, idiomatic Go; standard library first; newest Go (see `go.mod`). Layout `cmd/` + `internal/`.
- Comments only for a non-obvious *why* (security reasons, surprising upstream behaviour). No doc
  comments that restate a name; a clearer name beats a comment.
- Prefer language and library defaults over custom code (for example Go's default SIGTERM handling).
- Errors: wrap with context where the callee doesn't already give it (API errors already include
  method and URL); join independent failures; fail closed when access is in doubt.
- Tests: arrange-act-assert, behaviour-named tests, one concept per test, fakes over mocks.
- A reported problem needs a concrete failing case. Items in section 13 are decisions; reopen one only
  if the expected load or a new fact breaks its premise.
