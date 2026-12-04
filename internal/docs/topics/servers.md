# Servers: new, existing, and many apps on one

Every plan needs a server to move the app to. Give it one of three ways:

| Flags on `plan` | What it means |
|---|---|
| `--new [--provider NAME] [--server NAME]` | Create a server at a cloud provider (default DigitalOcean) |
| `--host user@address [--server NAME]` | A server you already run, reached over SSH |
| `--server NAME` | Next to an app you've moved: a server from an earlier move, or one you saved with `servers add` (`paasout servers list`) |

    paasout plan do:acme-shop --new --server apps-1 --env-file shop.env
    paasout plan do:acme-shop --host root@203.0.113.10 --server apps-1 --env-file shop.env
    paasout plan do:acme-blog --server apps-1 --env-file blog.env

Planning only reads: it prices a new server, or inspects an existing one read-only. Nothing is
created or changed until `apply` runs an approved plan (`paasout docs approvals`).

## Create a new server

`--new` creates an Ubuntu 24.04 server at a cloud provider. The plan shows the size, the region
and the monthly price before anything is created; creating it is a `costs-money` action.

| `--provider` | Cloud | Credentials (env vars) | SSH user |
|---|---|---|---|
| `digitalocean` (default) | DigitalOcean | `DIGITALOCEAN_TOKEN` (or `DIGITALOCEAN_ACCESS_TOKEN`) | root |
| `hetzner` | Hetzner Cloud | `HCLOUD_TOKEN` | root |
| `vultr` | Vultr | `VULTR_API_KEY` | root |
| `linode` | Akamai Linode | `LINODE_TOKEN` | root |
| `lightsail` | Amazon Lightsail | `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` | ubuntu |
| `scaleway` | Scaleway | `SCW_SECRET_KEY` and `SCW_DEFAULT_PROJECT_ID` | root |

Where to create each, and what it needs:

- **DigitalOcean**: a token at
  [cloud.digitalocean.com/account/api/tokens](https://cloud.digitalocean.com/account/api/tokens)
  with the custom scopes droplet (create, read), ssh_key (create, read) and sizes (read). Add
  `app:read` if the same token also reads App Platform apps.
- **Hetzner Cloud**: an API token in the project (Security > API tokens) with Read & Write
  permission. Hetzner tokens are per project and have no finer scopes. Prices are in EUR and
  shown as about-USD.
- **Vultr**: enable the API and copy your personal access token at
  [my.vultr.com/settings/#settingsapi](https://my.vultr.com/settings/#settingsapi). Vultr keys have
  full account access: restrict them to your IP under Access Control.
- **Akamai Linode**: a personal access token at
  [cloud.linode.com/profile/tokens](https://cloud.linode.com/profile/tokens) with Linodes:
  Read/Write (plus VPCs: Read/Write if you use `--vpc`; everything else No Access).
- **Amazon Lightsail**: an access key for an IAM user whose policy allows
  `lightsail:GetBundles`, `GetKeyPairs`, `ImportKeyPair`, `GetInstances`, `GetInstance`,
  `CreateInstances`, `TagResource` and `OpenInstancePublicPorts`. Add `AWS_SESSION_TOKEN` for
  temporary credentials; `AWS_REGION` sets the home region (default `us-east-1`). The server's
  ssh user is `ubuntu`.
- **Scaleway**: an API key at
  [console.scaleway.com/iam/api-keys](https://console.scaleway.com/iam/api-keys) for an IAM
  application or user whose policy grants, on your project, InstancesFullAccess,
  BlockStorageFullAccess and SSHKeysFullAccess (plus PrivateNetworksFullAccess with `--vpc`).
  `SCW_DEFAULT_PROJECT_ID` is the project id from the project settings. Prices are in EUR and
  shown as about-USD.

When credentials are missing, the plan says where to create them and which permissions they
need. `paasout targets` lists the providers. PaaSOut never prints credentials.

### Name, region and size

- **Name**: `--server apps-1` names the server (at the provider and in `paasout servers list`). Without
  it the name is `paasout-<app>`. A name you already have a server under is refused with
  `--new`, unless PaaSOut itself created that server: then the plan targets it as the existing
  server it is.
- **Region**: `--region nyc1` picks one. Otherwise PaaSOut picks the provider's region nearest
  to where the app runs now. An App Platform app moving to DigitalOcean gets the same region, so
  the droplet can join the app's VPC: when the spec names a VPC and you don't pass `--region`,
  the droplet joins it, and private database hostnames keep working. `--vpc <id>` joins a
  private network you choose (DigitalOcean, Hetzner, Vultr, Linode, Scaleway). With no region
  to go by, the defaults are `nyc1`, `fsn1`, `ewr`, `us-east`, `us-east-1a` and `fr-par-1`.
- **Size**: `--size s-2vcpu-4gb` picks one (each provider's slugs; `paasout targets --json`
  links its list). Otherwise PaaSOut picks the cheapest shared-CPU x86 size offered in the
  region with enough memory for the app plus about 1 GB for the system, and never less than
  2 GB (image builds want the headroom). A size not offered in the region is refused.
  `paasout targets sizes --provider hetzner --region fsn1 --memory-mb 3072` lists the sizes it
  chooses from, cheapest first, marking which fit and which it would pick (read-only; needs the
  provider's token). The app's memory is its services and workers at their platform sizes,
  plus an allowance for each database that runs on the server (moved with `--databases move`,
  or a dev database recreated there): Postgres 512 MB, MySQL 768 MB, MongoDB 512 MB, Redis or
  Valkey 128 MB. Attached and kept databases count nothing.
- **SSH key**: your public key (`~/.ssh/id_ed25519.pub`, `id_ecdsa.pub` or `id_rsa.pub`, or
  `--ssh-key path.pub`) is added to your provider account unless it's there already.

### First boot

Every new server, whatever the provider, gets the same first-boot setup (cloud-init):

- Docker (from get.docker.com), and git, curl and openssl;
- a firewall (ufw) that lets in only ssh, 80/tcp, 443/tcp and 443/udp;
- 2 GB of swap (`/swapfile`), so builds don't run out of memory;
- `/opt/paasout/apps` and the `paasout` Docker network.

It also turns on two safety defaults:

- **Automatic security updates** with unattended-upgrades, daily. It never reboots on its own,
  so apps aren't restarted unexpectedly: reboot when convenient after a kernel update.
- **Key-only SSH**: password and keyboard-interactive logins are off. root keeps key login
  (`PermitRootLogin prohibit-password`), and Lightsail's `ubuntu` user keeps its key. If sshd
  rejects the new setting, it's removed rather than applied, so you're never locked out.

`--skip security-updates` on `plan` leaves both out (`paasout docs keep-and-skip`).

If an apply fails after the server was created, run the same plan again: PaaSOut finds the
server it created (same plan, provider, region and size) and reuses it instead of creating a
second one.

## Use a server you already run

`--host user@address` uses a server you already run, over ssh with your own keys and
`~/.ssh/config`. The user must be root or have passwordless sudo. For a non-standard port or a
particular key, set `PAASOUT_SSH_OPTIONS` (for example `-p 2222 -i ~/.ssh/deploy_key`).

The plan inspects it read-only first: OS and CPU, RAM (total and available), free disk, Docker and
the Compose plugin, git/curl/openssl, what listens on ports 80 and 443, running containers, which
runtimes are installed (PaaSOut's compose edge, Coolify, Dokploy, Dokku, kamal-proxy) and the apps
PaaSOut already deployed there. Apply then installs Docker and the Compose plugin (get.docker.com)
and git, curl and openssl if they're missing. It doesn't add a firewall, swap or any security
setting.

PaaSOut never changes security settings on a server it didn't create. The plan and
`paasout servers inspect` report them instead, with the commands to change each.

**Security updates off** (info): unattended-upgrades isn't installed or isn't on. To turn it on
(security updates only, no automatic reboots):

    sudo apt-get install -y unattended-upgrades
    printf 'APT::Periodic::Update-Package-Lists "1";\nAPT::Periodic::Unattended-Upgrade "1";\n' \
      | sudo tee /etc/apt/apt.conf.d/20auto-upgrades

**SSH accepts passwords** (warning). First check you can log in with your key, then:

    printf 'PasswordAuthentication no\nKbdInteractiveAuthentication no\n' \
      | sudo tee /etc/ssh/sshd_config.d/00-paasout.conf
    sudo sshd -t && (sudo systemctl reload ssh || sudo systemctl reload sshd)

The first apply to a `--host` server saves it in your servers list, under `--server NAME` or,
without it, under its address.

## Your servers list

PaaSOut remembers servers in `~/.paasout/servers.json` (or `$PAASOUT_HOME`): the ones it created
and the ones you used or added. It holds names, hosts, provider, size and app names; no secrets.

    paasout servers list                                   # every server and its apps
    paasout servers add apps-2 --host root@203.0.113.20    # save one you already run
    paasout servers inspect apps-1                         # read-only look at it
    paasout servers remove apps-2                          # forget it

- `servers add NAME --host user@address` checks that ssh works and saves the server. It changes
  nothing on the machine. It won't re-point an existing name at a different host unless you pass
  `--replace` (plans and approvals for that name must then be redone); over MCP that's refused,
  and a person runs it in a terminal.
- `servers inspect NAME` shows OS, CPU, RAM (and available), free disk, Docker, each app PaaSOut
  deployed there with the memory it reserves and its domains, and the security findings above.
- `servers remove NAME` forgets the server. The machine, and every app on it, is untouched. To
  take an app off a server, use `paasout remove` (`paasout docs remove`).

## Put many apps on one server

Move the first app with `--new --server apps-1`, and the next ones with `--server apps-1`:

    paasout plan do:acme-shop --new --server apps-1 --env-file shop.env
    paasout plan do:acme-blog --server apps-1 --env-file blog.env

Every runtime keeps each app's `paasout.json` in `/opt/paasout/apps/<app>`, so each plan sees
every app on the server, whatever deployed it, and checks:

- **Capacity**: the memory this app reserves (its databases on the server included, as above),
  plus what the other apps reserve, plus about 1 GB for the system, against the server's RAM. The plan prints it
  (`Capacity: 1536 MB for this app + 1024 MB for acme-shop + ~1024 MB system, on 4096 MB: fits.`)
  and warns when it's tight. Containers are capped at their old platform sizes, so real use is
  often lower; watch `free -m`, or resize the server at your provider.
- **Domains**: a domain another app on the server already serves is a blocker. Remove it from one
  of the apps first.
- **One runtime per server**: the runtime owns ports 80 and 443, so a plan refuses to put Compose
  next to Coolify, Coolify next to Dokploy, and so on. Every app on a server uses the same
  runtime.
- **The same app again**: planning an app that's already there warns that apply replaces and
  redeploys it. Deploying it with a different runtime is a blocker. `--name` deploys a second
  copy under another name.
- **App names**: an app's name on the server is lowercase letters, digits and single hyphens
  (capitals, spaces and other characters become hyphens). A name with a run of hyphens, such as
  `acme---staging`, is refused: it would share `acme-staging`'s volumes. Pick another with `--name`.
- **Savings**: on a server you already pay for, the new cost is $0 (shared with the apps there).

With the compose runtime, each app is its own Compose project and one shared Caddy routes every
app's domains with automatic HTTPS. With Coolify, Dokploy, Kamal or Dokku, each app is one more
app there.

## The preview URL

After apply, every app answers on `https://<app>.<server-ip>.sslip.io` with a real certificate,
before DNS changes. `paasout verify <app> --server <name>` checks it, the health check, and
whether each domain points at the server yet.
