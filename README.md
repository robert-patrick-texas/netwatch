# netwatch

netwatch checks your servers and services over the network, keeps the results, and tells you
when one goes down. It is one Linux executable: the daemon, the web UI, the command line and
a terminal UI.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/overview-dark.png">
  <img src="docs/images/overview-light.png" alt="The overview: a count for each state, the problems first, then each group with its monitors, their last 30 checks and their latency">
</picture>

## What it does

- **Checks:** HTTP, ping over IPv4 and IPv6, TCP, TLS certificates, DNS, SSH and SNMP (versions 1,
  2c and 3), every 10 seconds to 15 minutes.
- **States you can trust:** a monitor is down only after several failures in a row. Time with
  no data is unknown: it never counts as up or as down.
- **History:** latency charts, incidents, and availability for the last 24 hours and 7 days. A
  longer report covers only the last 8 days for now. Pauses and maintenance windows do not count
  against any of them.
- **Notifications:** webhook, ntfy, Slack, Discord, Telegram and email. You set them up through
  the API.
- **Status pages:** a public page shows the name and state of each monitor that you choose, and
  no addresses.
- **Access:** tokens with three roles (viewer, operator, admin), and TLS built in or from a
  reverse proxy.
- **Storage:** SQLite, with nothing to set up, or PostgreSQL. Each result goes to a spool on disk
  first, so results wait there while the database is away.
- **Automation:** a REST API with live updates, import from YAML or JSON, and Prometheus metrics.

## Start in five minutes

You need Linux, `make` and Go 1.27 or newer. In a copy of this repository, build netwatch and
start it:

```bash
make build
./bin/netwatch daemon --data-dir ./data
```

Leave it running. In a second terminal, add the monitors of the pictures on this page: well-known
public services such as Google, Cloudflare and Microsoft 365. (`import --preview` says what an
import would do, and changes nothing.)

```bash
./bin/netwatch import examples/public-services.yaml
./bin/netwatch status
```

Open <http://127.0.0.1:19850/>. A monitor is unknown until its first check. That takes up to a
minute here, and up to five for the US government group.

Add a monitor of your own, on the page or here. This one is checked at once:

```bash
./bin/netwatch add --name my-site --type http --target https://example.com/ --interval 1m
```

netwatch listens on this computer only, and has not asked for a token yet. As soon as you make the
first token, the page and every command need one:

```bash
./bin/netwatch token create --name me --role admin
export NETWATCH_TOKEN=nw_...   # the "secret" that the command printed
./bin/netwatch status
```

To start again from nothing, stop the daemon with Ctrl+C and delete the directory `data`. To
install netwatch as a service, from a package or in a container, read
[docs/INSTALL.md](docs/INSTALL.md).

## A tour

### One monitor

Its availability, its latency over 2 hours to 30 days, its last checks, its incidents and its
settings. "Check now" runs a check at once. "Maintenance" goes on measuring, but sends no
notifications.

![The page of one monitor: two availability figures, the latency chart, the recent checks and the incidents](docs/images/monitor.png)

### Change it

Every setting has a field, and only the type is fixed. A change takes effect at the next check,
and the history stays. A viewer sees the same pages without the buttons.

<img src="docs/images/edit.png" width="440" alt="The form that edits a monitor: name, type, target, group, interval and tags">

### On a phone

The same page fits a small screen. It has light and dark themes, and one with high contrast.

<img src="docs/images/phone.png" width="300" alt="The overview on a phone, with one block for each monitor">

### A public status page

Anyone can open this page, with no token. It needs the IDs of the monitors, which `jq` takes from
the status here:

```bash
ids=$(./bin/netwatch status --json | jq -r 'map(.monitor_id) | join(",")')
./bin/netwatch status-page create --slug services --title "Public services" --public --monitors "$ids"
```

It is then at <http://127.0.0.1:19850/status/services>.

<img src="docs/images/status-page.png" width="600" alt="A public status page: the name and the state of each service">

### In a terminal

`./bin/netwatch tui` shows the live status in a terminal, also over SSH: `/` filters, `p` pauses
and `q` quits. The command line does the rest: `./bin/netwatch help` lists the commands.

## Docs

The same pages are [a website](https://robert-patrick-texas.github.io/netwatch/).

| Read | For |
|---|---|
| [INSTALL](docs/INSTALL.md) | The package, the container, the service, the first token |
| [TLS](docs/TLS.md) | Certificates, and a reverse proxy such as nginx |
| [BACKUP](docs/BACKUP.md), [UPDATE](docs/UPDATE.md) | Backup and restore, and new versions |
| [MEASUREMENT](docs/MEASUREMENT.md) | The checks and their parameters, the states, how availability is counted |
| [PARITY](docs/PARITY.md) | Each operation in the command line, the web UI and the API, and the import file |
| [SPOOL](docs/SPOOL.md) | What happens to results when the database is away |
| [ARCHITECTURE](docs/ARCHITECTURE.md), [DECISIONS](docs/DECISIONS.md), [BENCH](docs/BENCH.md) | How it is built, why, and how fast it is |
| [ROADMAP](docs/ROADMAP.md), [CHANGELOG](CHANGELOG.md) | What is missing, what is next, and what changed |

To work on netwatch, read [AGENTS.md](AGENTS.md). `make check` runs what every change must pass,
and `make help` lists the rest.

netwatch has the [Apache-2.0](LICENSE) license. `netwatch licenses` prints it, with the licenses of the
modules inside the executable.
