# headscale-acl-sync

headscale-acl-sync keeps the groups in a [Headscale](https://github.com/juanfont/headscale) policy in sync
with [Authentik](https://goauthentik.io) groups, so you decide in Authentik who belongs to which ACL
group. It's for self-hosted setups where users sign in to Headscale through Authentik.

It manages only the members of groups. Your ACL rules, hosts, and tag owners stay as you write them, and
it never creates or deletes Headscale users or devices. Two features are optional: it can
[cut off users who lose access](#cut-off-users-who-lose-access) by expiring their devices, and
[post to Discord](#get-notified-about-devices) when a device joins or expires.

## How it works

Every Authentik group whose name starts with `headscale-` becomes a policy group: `headscale-admins`
becomes `group:admins`. Its members are the active, direct members of the Authentik group, listed by the
email that their Headscale user has. For example, if Alice and Bob are in the Authentik group
`headscale-admins`, the policy gets the following group:

```json
"group:admins": ["alice@example.com", "bob@example.com"]
```

On each sync, headscale-acl-sync does the following:

- It sets the members of every synced group.
- It empties every other group in the policy, but keeps its key, so rules that use the group stay valid
  and match nobody.
- It adds groups that are missing after the last group in the policy.
- It rewrites only the member lists that change. Comments and formatting in the rest of the policy stay
  as they are, byte for byte. A policy without any groups yet is formatted as a whole, once.
- It writes nothing when nothing changed.

It syncs when it starts and then every 5 minutes by default.

## Before you begin

You need the following:

- Headscale 0.29.8 or later, with `policy.mode: database` and a policy already loaded.
- Headscale users who sign in through Authentik (OIDC). Headscale stores a user's email only when
  Authentik marks it as verified, or when `oidc.email_verified_required` is `false`.
- An Authentik that marks an email as verified only when its owner proved it, so nobody can take over a
  group member's place with their email. Check the following:
  - Authentik is version 2025.10 or later. Earlier versions mark every email as verified.
  - In **System > Settings**, **Allow users to change email** is off.
  - Your enrollment flow verifies email addresses.
- Docker Compose, with Authentik and Headscale on a network that the new container can join.

## Set up

### Create an Authentik API token

1. In Authentik, go to **Directory > Users**, click **New User**, and select **Service Account**.
2. Name the account `headscale-acl-sync`, turn off **Create group**, and finish. You don't need the
   password that Authentik shows.
3. Go to **Directory > Roles** and create a role named `headscale-acl-sync`.
4. On the role's **Permissions** tab, assign the global permissions **Can view group** and **Can view
   user**.
5. Go to **Directory > Users**, open `headscale-acl-sync`, and on its **Roles** tab click **Add to
   existing role** and select the role.
6. Go to **Directory > Tokens and App passwords** and create a token for the user `headscale-acl-sync`,
   with **Intent** set to **API Token** and an expiry date that suits you.
7. Copy the token's value.

### Store the credentials

1. Create a Headscale API key:

   ```sh
   docker exec headscale headscale apikeys create --expiration 365d
   ```

2. Store both secrets in files that the container user `65534` can read:

   ```sh
   dir=/srv/appdata/headscale_acl_sync/secrets
   sudo mkdir -p "$dir"
   printf %s 'AUTHENTIK_TOKEN'   | sudo tee "$dir/acl_sync_authentik_token" >/dev/null
   printf %s 'HEADSCALE_API_KEY' | sudo tee "$dir/acl_sync_headscale_api_key" >/dev/null
   sudo chown -R 65534:65534 "$dir"
   sudo chmod 0500 "$dir" && sudo chmod 0400 "$dir"/*
   ```

   Replace `AUTHENTIK_TOKEN` with the Authentik token and `HEADSCALE_API_KEY` with the key from step 1.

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
         DRY_RUN: 'true'
       secrets: [acl_sync_authentik_token, acl_sync_headscale_api_key]
       networks: [internal_network]
       depends_on:
         headscale: {condition: service_healthy}

   secrets:
     acl_sync_authentik_token:
       file: /srv/appdata/headscale_acl_sync/secrets/acl_sync_authentik_token
     acl_sync_headscale_api_key:
       file: /srv/appdata/headscale_acl_sync/secrets/acl_sync_headscale_api_key
   ```

   Replace `internal_network` with the network that reaches Authentik and Headscale, and set
   `AUTHENTIK_URL` and `HEADSCALE_URL` to their addresses on that network.

   Authentik rejects host names that contain an underscore, such as the container name
   `authentik_server`, with `400 Bad Request`. To reach it as `authentik`, give its server container a
   network alias:

   ```yaml
   networks:
     internal_network:
       aliases: [authentik]
   ```

2. Start the container in dry-run mode and watch its logs:

   ```sh
   docker compose up -d acl-sync && docker compose logs -f acl-sync
   ```

   In dry-run mode, headscale-acl-sync only logs the changes that it would make, one line per group:

   ```text
   level=INFO msg="group changed" group=group:admins from=[] to=[alice@example.com] dry_run=true
   ```

3. If the changes are what you expect, remove `DRY_RUN` from `compose.yaml` and run
   `docker compose up -d acl-sync` again.

To confirm that it works, check the container's health:

```sh
docker inspect --format '{{.State.Health.Status}}' headscale_acl_sync
```

The command prints `healthy` after the first successful sync.

## Cut off users who lose access

By default, a user who loses access in Authentik keeps their devices connected until each node key
expires. To cut them off at the next sync, set `ACCESS_GROUP` to the Authentik group whose members may
use the tailnet, such as `headscale`. headscale-acl-sync then expires every device of a user who isn't an
active member of that group or one of its child groups. An expired device disconnects and has to sign in
again.

Expiry relies on the email requirements in [Before you begin](#before-you-begin): otherwise a removed
user could change their email to a member's and keep their devices.

To let only members of the group sign in, so that an expired device can't sign in again, bind the group
to the Headscale application in Authentik:

1. Go to **Applications > Applications** and open the Headscale application.
2. On the **Policy / Group / User Bindings** tab, click **Bind existing policy / group / user**.
3. On the **Group** tab, select the group and click **Create**.

To turn it on, do the following:

1. In `compose.yaml`, add `ACCESS_GROUP: headscale` and `DRY_RUN: 'true'` to the service's
   `environment`.
2. Start the service and follow its logs:

   ```sh
   docker compose up -d acl-sync && docker compose logs -f acl-sync
   ```

   Each device that would be expired gets one line:

   ```text
   level=INFO msg="node expired" node=bob-phone owner=bob@example.com dry_run=true
   ```

3. If only the expected devices are listed, remove `DRY_RUN` and run `docker compose up -d acl-sync`
   again.

The following devices are never expired:

- Tagged devices, such as subnet routers and exit nodes: they belong to their tags, not to the user who
  added them.
- Devices of users that you created with `headscale users create`.

Tagged devices keep their access after their owner loses it, so list only admins in the policy's
`tagOwners`: a tag owner can tag their own devices with `tailscale up --advertise-tags`.

If several Headscale users share an email, in any letter case, their devices are expired even if the
email belongs to a member, so a second account can't keep its devices through a member's email. The
group sync logs a warning about the shared email.

If you change a member's email in Authentik, their devices are expired until they sign in again,
because Headscale updates a user's email only when they sign in.

If the group doesn't exist, or none of its active members has an email, the sync fails, the container
turns unhealthy, and nothing is expired, so a typo can't cut off everybody. The groups are still synced.
To give a user access again, add them to the group. They sign in again on each device.

## Get notified about devices

headscale-acl-sync can post to a Discord channel when a device joins the tailnet, and when it expires a
device:

```text
Device bob-phone of bob@example.com joined the tailnet.
Device old-laptop of carol@example.com expired: not in the Authentik group headscale.
```

To set it up, do the following:

1. In Discord, go to **Server Settings > Integrations > Webhooks**, click **New Webhook**, choose the
   channel, and click **Copy Webhook URL**.
2. Store the URL with the other secrets:

   ```sh
   file=/srv/appdata/headscale_acl_sync/secrets/acl_sync_discord_webhook_url
   printf %s 'WEBHOOK_URL' | sudo tee "$file" >/dev/null
   sudo chown 65534:65534 "$file" && sudo chmod 0400 "$file"
   ```

   Replace `WEBHOOK_URL` with the URL from step 1.

3. In `compose.yaml`, add the variable and the secret to the service, and keep its other variables and
   secrets:

   ```yaml
   services:
     acl-sync:
       environment:
         DISCORD_WEBHOOK_URL_FILE: /run/secrets/acl_sync_discord_webhook_url
       secrets:
         - acl_sync_authentik_token
         - acl_sync_headscale_api_key
         - acl_sync_discord_webhook_url

   secrets:
     acl_sync_discord_webhook_url:
       file: /srv/appdata/headscale_acl_sync/secrets/acl_sync_discord_webhook_url
   ```

4. Run `docker compose up -d acl-sync`.

Keep the following in mind:

- A device is announced at the next sync after it joins: within 5 minutes with the default interval.
- The first sync after the container starts only records the devices, so devices that join while it's
  stopped aren't announced.
- If posting fails, headscale-acl-sync logs a warning and posts up to the last 100 lines again at the
  next sync, so a message whose reply got lost can appear twice. A failed post doesn't fail the sync or
  the health check, so check the logs if messages stop arriving.
- A message that doesn't fit Discord's limit ends with `... and N more, see the logs`.
- In dry-run mode, joined devices are announced, but devices that would be expired aren't.

## Configuration

All settings are environment variables. Credentials are read only from files, never from the
environment. If settings are missing or invalid, the container stops with an error that names each of
them.

| Variable | Default | Description |
|---|---|---|
| `AUTHENTIK_URL` | Required | Authentik base URL, `http` or `https`. |
| `HEADSCALE_URL` | Required | Headscale base URL, `http` or `https`. |
| `AUTHENTIK_TOKEN_FILE` | `/run/secrets/acl_sync_authentik_token` | File with the Authentik token. |
| `HEADSCALE_API_KEY_FILE` | `/run/secrets/acl_sync_headscale_api_key` | File with the Headscale API key. |
| `GROUP_PREFIX` | `headscale-` | Prefix of the Authentik groups to sync, case-sensitive. |
| `ACCESS_GROUP` | None | Authentik group whose members, and those of its child groups, keep their devices. Other users' devices are expired. |
| `DISCORD_WEBHOOK_URL_FILE` | None | File with a Discord webhook URL. If set, joined and expired devices are posted to Discord. |
| `SYNC_INTERVAL` | `5m` | Time between syncs, at least `30s`. |
| `DRY_RUN` | `false` | If `true`, logs the changes instead of writing them or expiring devices. |

## Behavior

The following table shows how changes in Authentik reach the policy at the next sync:

| In Authentik | In the policy |
|---|---|
| Group `headscale-X` has members | `group:X` lists the Headscale emails of its active, direct members. |
| Group `headscale-X` has no members | `group:X` is `[]`, so rules that use it match nobody. |
| A user is removed from `headscale-X` | The user's email is removed from `group:X`. |
| A user is deactivated or deleted | The user's email is removed from every group. |
| Group `headscale-X` is deleted or renamed | `group:X` is emptied. |
| A user is only in a child group of `headscale-X` | The user is left out: only direct members count. |
| A member has never signed in to Headscale | The member is left out until their first sign-in creates their Headscale user. |
| Several Headscale users share an email, in any letter case | The email is left out, with a warning, so a lookalike account can't take a member's place. |
| A group name has characters other than letters, digits, `.`, `_`, or `-` after the prefix | The group is skipped, with a warning. |
| A group is named `headscale`, without the `-` | The group isn't synced, so you can use it as a parent group or as the `ACCESS_GROUP`, for example to restrict sign-ins. |

Emails are compared without regard to letter case and written as Headscale stores them.

A failed sync is retried at the next interval. The group sync and device expiry run independently, so a
failure in one doesn't stop the other:

| Failure | Result |
|---|---|
| Headscale has no policy loaded | The sync fails. |
| A policy group isn't a list of strings, or the `groups` key is spelled in another letter case | The sync fails. |
| Headscale rejects the new policy | The sync fails, and the previous policy stays active. |
| Headscale can't expire a device | The sync fails, and the other devices are still expired. |
| Authentik or Headscale is unreachable, or a credential is invalid or expired | The sync fails, and the container turns unhealthy. |

### Limitations

- Without an [access group](#cut-off-users-who-lose-access), removing a user from every group doesn't
  disconnect their devices, and rules for `autogroup:member` still apply to them.
- Headscale can't reject a write that is based on an outdated read, so if you edit the policy between
  headscale-acl-sync reading and writing it, your edit is lost. To keep that window short, it reads the
  policy last, right before writing it.

## Logs

headscale-acl-sync logs each change after it's written, or instead of writing it in dry-run mode, with
one line per changed group:

```text
level=INFO msg="group changed" group=group:server from=[alice@example.com] to=[]
```

With `ACCESS_GROUP` or `DISCORD_WEBHOOK_URL_FILE` set, it also logs each device that joins, and each
device that it expires. Logs call devices nodes, as Headscale does:

```text
level=INFO msg="node joined" node=bob-phone owner=bob@example.com
level=INFO msg="node expired" node=bob-phone owner=bob@example.com
```

In dry-run mode, each changed group and expired device ends with `dry_run=true`. A sync that changes
nothing logs nothing. A failed sync logs `msg="sync failed"` with the reason, and a failed post to
Discord logs `level=WARN msg="notification failed"`.

## Health check

After each successful sync, headscale-acl-sync updates the file `/dev/shm/acl-sync.healthy`. `/dev/shm` is
a tmpfs for each container that stays writable when the root filesystem is read-only. The image's
`HEALTHCHECK` runs `acl-sync healthcheck`, which reports healthy while the last successful sync is at most
3 intervals old: 15 minutes with the default interval.

## Security

- The image is built `FROM scratch` and holds only a static binary owned by root and the CA certificates,
  with no shell or package manager. It runs as the unprivileged user `65534:65534` and works with a
  read-only root filesystem, no capabilities, and `no-new-privileges`.
- It opens no ports. Tokens are sent only to the configured URLs: redirects aren't followed, and URLs that
  contain credentials are rejected.
- Responses are limited to 16 MiB. Requests to Authentik and Headscale time out after 30 seconds, and
  posts to Discord after 10.
- Group names are validated before they're written, and the policy is edited as a parsed document, never
  as text. Group membership and activity are checked on Authentik's results too, not only through its
  query filters.
- The Discord webhook URL is a secret, because anyone who has it can post to the channel. It's read only
  from a file, must point to Discord over HTTPS, and never appears in the logs. Messages are posted as a
  code block with mentions turned off, so device names can't ping anyone or add links.
- The base image and GitHub Actions are pinned by digest, and Go modules by `go.sum`. CI runs
  `govulncheck` on every change and every week.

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

Every image has a build provenance attestation that records the commit and workflow it was built from.
To read it, run the following command:

```sh
docker buildx imagetools inspect ghcr.io/guzlewski/headscale-acl-sync:latest --format '{{json .Provenance}}'
```

Renovate keeps the dependencies up to date, including Go in `go.mod` and the builder image together. After CI
passes, it merges updates other than major ones automatically, 3 days after their release, and security
fixes without waiting. Every change to the image that's merged to `master` is released as the next patch
version, with a GitHub release and both image tags. For a minor or major release, run the CI workflow
manually and choose the part of the version to increase.

## Development

The repository has the following layout:

```text
cmd/acl-sync         entry point, configuration, health check, and the sync itself
internal/api         JSON client with a bearer token, no redirects, and size limits
internal/authentik   reads group members from the Authentik API
internal/discord     posts messages to a Discord webhook
internal/headscale   reads users, devices, and the policy from the Headscale API, writes the policy, and
                     expires devices
internal/policy      sets the groups of a HuJSON policy, keeping its layout
tests/               smoke tests that run the image hardened against fake APIs
```

To test your changes, run the following commands. The smoke tests need Docker and Python 3.

```sh
go test -race ./...
golangci-lint run
docker build -t headscale-acl-sync:dev .
tests/smoke.sh headscale-acl-sync:dev
```

## License

headscale-acl-sync is licensed under the [MIT License](LICENSE).
