# headscale-acl-sync

headscale-acl-sync keeps the groups in a [Headscale](https://github.com/juanfont/headscale) policy in sync
with [Authentik](https://goauthentik.io) groups, so you decide in Authentik who belongs to which ACL
group. It's for self-hosted setups where users sign in to Headscale through Authentik.

It rewrites only the policy's `groups` section and formats the rest of the policy, keeping your ACL
rules, hosts, tag owners, and their comments. It never creates or deletes Headscale users, devices, or
pre-auth keys. It also [cuts off users who lose access](#cut-off-users-who-lose-access) by expiring
their devices and pre-auth keys.

## How it works

Every Authentik group whose name starts with `headscale-` becomes a policy group: `headscale-admins`
becomes `group:admins`. Its members are the active, direct members of the Authentik group, listed by
their provider ID: the ID that Headscale gives a user at their first sign-in, made of the OIDC issuer and
the user's hashed ID in Authentik, and only if they are also members of the `ACCESS_GROUP`.
headscale-acl-sync appends an `@` to each one, because Headscale
requires it in a user reference, and adds a comment with the user's email in Authentik, or their
username if they have no email.
For example, if Alice and Bob are in the Authentik group `headscale-admins`, the policy gets the
following group:

```jsonc
"group:admins": [
	"https://auth.example.com/application/o/headscale/5f0c9a2e41d7b8c3a6e9f1d2b4c7a8e0f3d6b9c2a5e8f1d4b7c0a3e6f9d2b5c8@", // alice@example.com
	"https://auth.example.com/application/o/headscale/a1b2c3d4e5f60718293a4b5c6d7e8f9011223344556677889900aabbccddeeff@", // bob@example.com
],
```

Headscale matches a provider ID before emails and names, and only Authentik can issue one. So nobody
can take a member's place with an email or a username, and a new member gets their groups the moment
they first sign in. The comments are only for reading: Headscale ignores them. After a user changes
their email or username, the next sync updates their comments.

headscale-acl-sync manages the policy's `groups` section as a whole. On each sync, it does the
following:

- It sets the members of every synced group.
- It empties every other group in the section, but keeps its key, so rules that use the group stay
  valid and match nobody.
- It writes the groups sorted by name, each member on its own line. Anything else that you write inside
  the section, such as comments, is replaced.
- It formats the whole policy, with tabs and LF line breaks. Your rules, their order, and comments
  outside the `groups` section stay.
- If the policy has no `groups` section yet, it adds one as the first key.
- It writes nothing when nothing changed.

It syncs when it starts and then every 5 minutes by default.

## Before you begin

You need the following:

- Headscale 0.29.8 or a later 0.29 release, with `policy.mode: database` and a policy already loaded.
  headscale-acl-sync uses the `/api/v1` API, which Headscale 0.30 deprecates, and isn't tested with it.
  API keys that you created on 0.29 may need to be reissued on later versions.
- Authentik 2025.12 or later.
- Headscale users who sign in through Authentik (OIDC), with the default **Subject mode** of the
  Headscale provider in Authentik: **Based on the User's hashed ID**. headscale-acl-sync computes each
  member's provider ID from it.
- An Authentik group whose members may use the tailnet, such as `headscale`, with at least one member
  who has signed in to Headscale. Otherwise every sync fails and changes nothing as soon as anyone has
  signed in. See [Cut off users who lose access](#cut-off-users-who-lose-access).
- Docker Compose, with Authentik and Headscale on a network that the new container can join.

## Set up

### Create an Authentik API token

1. In Authentik, go to **Directory > Users**, click **New User**, and select **Service Account**.
2. Name the account `headscale-acl-sync`, turn off **Create group**, and finish. You don't need the
   password that Authentik shows.
3. Go to **Directory > Roles** and create a role named `headscale-acl-sync`.
4. On the role's **Permissions** tab, assign the global permission **Can view group**. Authentik lists
   each group's members with it.
5. Go to **Directory > Users**, open `headscale-acl-sync`, and on its **Roles** tab click **Add to
   existing role** and select the role.
6. Go to **Directory > Tokens and App passwords** and create a token for the user `headscale-acl-sync`,
   with **Intent** set to **API Token** and an expiry date that suits you.
7. Copy the token's value.

### Store the credentials

1. Create a Headscale API key:

   ```sh
   docker compose exec headscale headscale apikeys create --expiration 365d
   ```

2. Store both secrets in files that the container user `65534` can read:

   ```sh
   {
     dir=/srv/appdata/headscale_acl_sync/secrets
     sudo install -d -m 0700 "$dir"
     for name in acl_sync_authentik_token acl_sync_headscale_api_key; do
       printf '%s: ' "$name"; stty -echo; read -r secret; stty echo; echo
       (umask 077 && printf %s "$secret" | sudo tee "$dir/$name" >/dev/null)
     done
     unset secret
     sudo chown -R 65534:65534 "$dir"
     sudo sh -c 'chmod 0400 "$1"/* && chmod 0500 "$1"' _ "$dir"
   }
   ```

   Paste the Authentik token first, then the Headscale API key from step 1. The prompts don't echo them,
   and they stay out of your shell history.

### Restrict sign-in

Let only members of the access group sign in, so that a user who loses access can't sign in again. Use
one of the following:

- **Headscale:** add the access group, such as `headscale`, to `oidc.allowed_groups` in Headscale's
  configuration. Authentik must send it in the `groups` claim. Members of its child groups might need
  their group listed too.
- **Authentik:** bind the access group to the Headscale application:
  1. Go to **Applications > Applications** and open the Headscale application.
  2. On the **Policy / Group / User Bindings** tab, click **Bind existing policy / group / user**.
  3. On the **Group** tab, select the access group and click **Create**.

### Start the container

1. Add the service to the `compose.yaml` that runs Headscale:

   ```yaml
   services:
     acl-sync:
       image: ghcr.io/guzlewski/headscale-acl-sync:latest
       container_name: headscale_acl_sync
       restart: unless-stopped
       read_only: true
       cap_drop: [ALL]
       security_opt: ['no-new-privileges:true']
       environment:
         AUTHENTIK_URL: http://authentik:9000
         HEADSCALE_URL: http://headscale:8080
         OIDC_ISSUER: https://auth.example.com/application/o/headscale/
         ACCESS_GROUP: headscale
         DRY_RUN: 'true'
       secrets: [acl_sync_authentik_token, acl_sync_headscale_api_key]
       networks: [NETWORK]
       depends_on: [headscale]

   secrets:
     acl_sync_authentik_token:
       file: /srv/appdata/headscale_acl_sync/secrets/acl_sync_authentik_token
     acl_sync_headscale_api_key:
       file: /srv/appdata/headscale_acl_sync/secrets/acl_sync_headscale_api_key
   ```

2. In the service, replace `NETWORK` with the network that reaches Authentik and Headscale, and set
   `AUTHENTIK_URL` and `HEADSCALE_URL` to their addresses on that network. Set `OIDC_ISSUER` to the
   `oidc.issuer` in Headscale's configuration, and `ACCESS_GROUP` to the group whose members may use the
   tailnet.
3. Optional: If Authentik's server container has an underscore in its name, such as `authentik_server`,
   give it a network alias. Authentik rejects hostnames that contain an underscore with
   `400 Bad Request`. To reach it as `authentik`, add the following to its service:

   ```yaml
   networks:
     NETWORK:
       aliases: [authentik]
   ```

4. Start the container in dry-run mode and watch its logs:

   ```sh
   docker compose up -d acl-sync && docker compose logs -f acl-sync
   ```

   In dry-run mode, headscale-acl-sync only [logs](#logs) the changes that it would make. Check every
   `node expired` and `pre-auth key expired` line: the first live sync disconnects each of those devices
   and disables each of those keys, so add anyone who should keep access to the `ACCESS_GROUP` first.
5. Optional: Back up the policy. The first live sync also formats the whole policy, which a dry run
   doesn't show:

   ```sh
   docker compose exec headscale headscale policy get > policy-backup.hujson
   ```

6. If the changes are what you expect, remove `DRY_RUN` from `compose.yaml` and run
   `docker compose up -d acl-sync` again.

To confirm that it works, check the container's health:

```sh
docker inspect --format '{{.State.Health.Status}}' headscale_acl_sync
```

The command prints `healthy` after the first successful sync.

## Cut off users who lose access

Headscale keeps a device connected until its node key expires, even after its user loses access in
Authentik, and a pre-auth key lets a device join without signing in at all. So at each sync,
headscale-acl-sync expires every device and every usable pre-auth key of a user who isn't an active
member of the `ACCESS_GROUP` or one of its child groups. An expired device disconnects and has to sign
in again, and an expired pre-auth key can't add devices.

[Restrict sign-in](#restrict-sign-in) to the access group, so that an expired device can't sign in
again. Users outside the group are also left out of the policy groups, but without that restriction they
still sign in and get a new device, which the next sync expires.

The following devices and pre-auth keys are never expired:

- Tagged devices, such as subnet routers and exit nodes: they belong to their tags, not to the user who
  added them.
- Pre-auth keys with tags: the devices that they add are tagged too.
- Devices and pre-auth keys of users that you created with `headscale users create`.

Tagged devices and tagged pre-auth keys keep their access after their owner loses it, so list only
admins in the policy's `tagOwners`, and give tagged pre-auth keys only to admins: a tag owner can tag
their own devices with `tailscale up --advertise-tags`. In `tagOwners`
and the rest of the policy that you write, refer to people only through synced groups, never by email or
username: Headscale rejects a policy in which an email or username matches more than one user, and
users can often change their own username.

Before it changes anything, each sync checks that at least one Headscale user who signed in through
OIDC is a member of the group. If no such user is a member, or if the group or Headscale's devices,
users, or pre-auth keys can't be read, the sync fails and changes nothing: no device or pre-auth key is
expired and the policy isn't written. So an empty group, a group name that doesn't exist, a wrong
`OIDC_ISSUER`, or an Authentik token that can't see users or groups can't cut off everybody or empty
every group. The check needs someone to have signed in, so until then a wrong `OIDC_ISSUER` isn't
caught. If you set `ACCESS_GROUP` to the wrong group that exists, the check can't tell either. In both
cases, check the dry run's logs.

To give a user access again, add them to the group. They sign in again on each device, and need new
pre-auth keys: expired ones stay expired.

## Configuration

All settings are environment variables. Credentials are read only from files, never from the
environment. If settings are missing or invalid, the container exits with an error that names each of
them.

| Variable | Default | Description |
|---|---|---|
| `AUTHENTIK_URL` | Required | Authentik base URL, `http` or `https`. |
| `HEADSCALE_URL` | Required | Headscale base URL, `http` or `https`. |
| `OIDC_ISSUER` | Required | The `oidc.issuer` in Headscale's configuration, such as `https://auth.example.com/application/o/headscale/`. |
| `AUTHENTIK_TOKEN_FILE` | `/run/secrets/acl_sync_authentik_token` | File with the Authentik token. |
| `HEADSCALE_API_KEY_FILE` | `/run/secrets/acl_sync_headscale_api_key` | File with the Headscale API key. |
| `GROUP_PREFIX` | `headscale-` | Prefix of the Authentik groups to sync, case-sensitive. |
| `ACCESS_GROUP` | Required | Authentik group whose members, and those of its child groups, keep their devices. Other users' devices and pre-auth keys are expired. Once anyone has signed in to Headscale, at least one member must have, or the sync fails. |
| `SYNC_INTERVAL` | `5m` | Time between syncs, at least `30s`. Until the first sync succeeds, it retries every 30 seconds. |
| `DRY_RUN` | `false` | If `true`, logs the changes instead of writing them or expiring devices and pre-auth keys. |

## Behavior

The following table shows how changes in Authentik reach the policy at the next sync:

| In Authentik | In the policy |
|---|---|
| A user is removed from `headscale-X` | The user is removed from `group:X`. |
| A user is deactivated or deleted | The user is removed from every group. |
| A user is removed from the `ACCESS_GROUP` | The user is removed from every group, even while still in `headscale-X`, and their devices and pre-auth keys are expired. |
| Group `headscale-X` is deleted, renamed, or has no members | `group:X` is `[]`, so rules that use it match nobody. |
| A user is only in a child group of `headscale-X` | The user is left out: only direct members count. |
| A group name has characters other than ASCII letters, digits, `.`, `_`, or `-` after the prefix | The group is skipped, with a warning. |
| A group is named `headscale`, without the `-` | The group isn't synced, so you can use it as a parent group or as the `ACCESS_GROUP`, for example to restrict sign-ins. |

A failed sync is retried at the next interval, or every 30 seconds until the first sync succeeds. A sync that keeps failing turns the container
[unhealthy](#health-check), even if only one of its parts fails. Devices and pre-auth keys are still
expired when the group sync fails, and the groups are still synced when a device or pre-auth key can't
be expired:

| Failure | Result |
|---|---|
| Authentik's groups or Headscale's devices, users, or pre-auth keys can't be read, the `ACCESS_GROUP` doesn't exist, or no Headscale user is a member of it | The sync fails, and nothing changes. |
| Headscale has no policy loaded | The sync fails. |
| The `groups` key appears twice, or is spelled another way that Headscale reads as `groups`, such as `Groups` or `group_s` | The sync fails. |
| Headscale rejects the new policy, for example because a policy `tests` entry fails once a member is removed from a group | The sync fails, and the previous policy stays active, so the groups don't change. Removed members stay in their groups until you fix the policy. Devices are still expired. |
| Headscale can't expire a device or pre-auth key | The sync fails, and the others are still expired. |
| Authentik or Headscale is unreachable, or a credential is invalid or expired | The sync fails, and nothing changes. |

Headscale can't reject a write that is based on an outdated read, so if you edit the policy between
headscale-acl-sync reading and writing it, your edit is lost. To keep that window short, it reads the
policy last, right before writing it.

## Logs

headscale-acl-sync logs each change after it's written, or instead of writing it in dry-run mode, with
one line per changed group. A list with more than one member is quoted:

```text
time=2026-12-18T10:00:00.000Z level=INFO msg="group changed" group=group:ops from=[alice@example.com] to="[alice@example.com bob@example.com]"
time=2026-12-18T10:00:00.000Z level=INFO msg="group changed" group=group:server from=[alice@example.com] to=[]
```

Logs name users as the policy's comments do: a removed user by the comment that they had. Rewrites that
change no members, such as updated comments or formatting, aren't logged.

It also logs each device and pre-auth key that it expires. Logs call devices nodes, as Headscale does,
and name a pre-auth key by its ID, as `headscale preauthkeys list` shows it:

```text
time=2026-12-18T10:00:00.000Z level=INFO msg="node expired" node=bob-phone owner=bob@example.com
time=2026-12-18T10:00:00.000Z level=INFO msg="pre-auth key expired" key=7 owner=bob@example.com
```

In dry-run mode, each changed group, expired device, and expired pre-auth key ends with `dry_run=true`.
A sync that changes nothing logs only warnings about skipped groups and members:

```text
time=2026-12-18T10:00:00.000Z level=WARN msg="skipping Authentik group: invalid policy group name after the prefix" group=headscale-a/b
time=2026-12-18T10:00:00.000Z level=WARN msg="skipping Authentik group member: not in the access group" group=headscale-ops member=bob@example.com
```

A failed sync logs `msg="sync failed"` with the reason:

```text
time=2026-12-18T10:00:00.000Z level=ERROR msg="sync failed" err="refusing to sync: no Headscale user is a member of access group \"headscale\" (is OIDC_ISSUER Headscale's oidc.issuer?)"
```

## Health check

After each successful sync, headscale-acl-sync updates the file `/dev/shm/acl-sync.healthy`. A sync
counts as successful only if every part of it succeeds: the access check, expiring devices and pre-auth
keys, and the group sync. The image's `HEALTHCHECK` runs `acl-sync healthcheck` every minute, and the
check passes while the last successful sync is at most 3 intervals old.

Docker reports the container's health as follows:

- `starting` until the first successful sync, which normally takes a few seconds.
- `healthy` from then on, while the check passes.
- `unhealthy` after 3 failed checks in a row. That's about 2 to 3 minutes after the last successful sync
  becomes older than 3 intervals: about 18 minutes with the default interval. If no sync succeeds after
  the container starts, it turns `unhealthy` about 5 minutes after it starts, whatever the interval.

Docker doesn't restart an unhealthy container. The status shows you that the logs need a look.

## Security

- The image is built `FROM scratch` and holds only a static binary owned by root and the CA certificates,
  with no shell or package manager. It runs as the unprivileged user `65534:65534` and works with a
  read-only root filesystem, no capabilities, and `no-new-privileges`.
- It opens no ports. Tokens are sent only to the configured URLs: redirects aren't followed, and URLs that
  contain credentials, a query, or a fragment are rejected.
- The image holds only the public CA certificates. For a private CA, mount its certificate file and
  set `SSL_CERT_FILE` to its path.
- Responses are limited to 16 MiB, and requests time out after 30 seconds.
- A comment that contains anything other than ASCII letters, digits, spaces, and `@._+-` is written as a quoted
  string with escapes, so a line break in an email or username can't end the comment and add policy.
- Group names are validated before they're written, and every group name and member is written as an
  escaped JSON string. A group that Authentik sends without its member list makes the sync fail,
  rather than counting as empty.
- The Go build image, the Dockerfile frontend, and the BuildKit image are pinned by digest, GitHub
  Actions by commit SHA, the buildx, golangci-lint, and govulncheck versions by tag, and Go modules by
  `go.sum`. CI runs `govulncheck` on every change and every week.

## Maintenance

### Renew credentials

The Headscale API key expires after 365 days, and the Authentik token on the expiry date that you chose
when you created it. Renew each one before it expires: an expired credential makes every sync fail. To
renew one, create a new token or key as in the setup steps, update its secret file, and restart the
container.

### Updates and image tags

The image is published for `linux/amd64` and `linux/arm64` with the following tags:

- `ghcr.io/guzlewski/headscale-acl-sync:latest`: the latest release.
- `ghcr.io/guzlewski/headscale-acl-sync:VERSION`: a specific release, for example `0.1.0`.

Every image carries BuildKit build provenance that records the commit and workflow it was built from.
The provenance isn't signed, so it shows how an image was built but doesn't prove it. To read it, run
the following command:

```sh
docker buildx imagetools inspect ghcr.io/guzlewski/headscale-acl-sync:latest --format '{{json .Provenance}}'
```

Renovate keeps the dependencies up to date, including Go in `go.mod` and the builder image together. After CI
passes, it merges updates other than major ones automatically, 3 days after their release, and security
fixes without waiting. Every change to the image that's merged to `master` is released as the next patch
version, with a GitHub release and both image tags. For a minor or major release, run the CI workflow
manually and choose the part of the version to increase.

## Development

[ARCHITECTURE.md](ARCHITECTURE.md) explains how a sync works, why the code is built this way, and which
trade-offs are deliberate. The repository has the following layout:

```text
cmd/acl-sync         entry point, configuration, health check, and the sync itself
internal/api         JSON client with a bearer token, no redirects, and size limits
internal/authentik   reads group members from the Authentik API
internal/headscale   reads devices, users, pre-auth keys, and the policy from the Headscale API,
                     writes the policy, and expires devices and pre-auth keys
internal/policy      sets the groups of a HuJSON policy and formats it, keeping its comments
tests/               smoke tests that run the hardened image against fake APIs
```

To test your changes, run the following commands. The smoke tests need Docker on Linux, because they use
host networking, and Python 3.

```sh
go test -race ./...
golangci-lint run
docker build -t headscale-acl-sync:dev .
tests/smoke.sh headscale-acl-sync:dev
```

## License

headscale-acl-sync is licensed under the [MIT License](LICENSE).
