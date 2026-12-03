# Installing PaaSOut

PaaSOut is one binary with no dependencies. It runs on your machine (or in CI) and reaches your
servers with your own `ssh` client. Nothing is installed on a server for PaaSOut itself, and
nothing on a server depends on PaaSOut staying installed.

## Install script (Linux and macOS)

    curl -fsSL https://PaaSOut.com/install.sh | sh

The script:

- detects your OS (Linux or macOS) and CPU (amd64 or arm64), and stops on anything else;
- asks GitHub's public release API for the latest release of `hillelcoren/paasout`;
- downloads `paasout_<version>_<os>_<arch>.tar.gz` and `checksums.txt` from that release, and
  refuses to install if the SHA-256 checksum doesn't match;
- installs the binary to `/usr/local/bin/paasout` when that directory is writable by you, else to
  `~/.local/bin/paasout` (it never runs sudo; make sure `~/.local/bin` is on your `PATH`);
- prints the installed version.

To install a particular version, set `PAASOUT_VERSION` for the shell that runs the script:

    curl -fsSL https://PaaSOut.com/install.sh | PAASOUT_VERSION=v0.1.0 sh

## Homebrew

    brew install hillelcoren/tap/paasout

On macOS the binaries aren't notarized, so the cask removes the quarantine flag on install;
otherwise macOS would refuse to run it.

## Go

With Go 1.27.4 or later:

    go install github.com/hillelcoren/paasout/cmd/paasout@latest

This builds from source into `$(go env GOPATH)/bin`. A build made this way reports its version as
`dev`, because release builds get their version number at build time.

## Windows

Download `paasout_<version>_windows_amd64.zip` (or `_arm64`) from the GitHub releases page of
`hillelcoren/paasout` and put `paasout.exe` on your `PATH`. The install script doesn't run on
Windows.

## Check that it works

    paasout version

prints `paasout <version>` (`paasout --version` does the same). Then:

    paasout                     # every command, with a one-line summary
    paasout docs                # these docs, offline
    paasout docs getting-started

Next: move your first app with `paasout docs getting-started`.

## What else you need

- An `ssh` client and an SSH key. PaaSOut uses your `ssh`, your keys, your agent and your
  `~/.ssh/config`; it never handles a private key. For a new server it uploads your public key
  (`~/.ssh/id_ed25519.pub`, then `id_ecdsa.pub`, then `id_rsa.pub`, or `--ssh-key path.pub`).
  Create one with `ssh-keygen -t ed25519` if you have none.
- For an API source or a new server, a token in an environment variable (`paasout docs sources`,
  `paasout docs servers`).

## Update

- Install script: run it again. It installs the latest release over the old binary.
- Homebrew: `brew upgrade paasout`.
- Go: run the same `go install ...@latest` again.

The files a plan generates record the PaaSOut version, so a plan made before an update is stale
after it: `apply` refuses with [PLAN_STALE](/docs/troubleshooting/#plan-stale). Plan again, and approve the new plan.

## Uninstall

Delete the binary (`rm /usr/local/bin/paasout` or `rm ~/.local/bin/paasout`), or
`brew uninstall paasout`.

PaaSOut keeps its local state in `~/.paasout` (or `$PAASOUT_HOME`): the server inventory
(`servers.json`), approvals and run records. It holds no secrets. Delete it too if you won't use
PaaSOut again. Your servers and the apps on them keep running: everything PaaSOut set up there is
plain files, containers and cron jobs (`paasout docs server-layout`).
