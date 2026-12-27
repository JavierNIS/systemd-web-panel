# systemd-web-panel

Web panel written in Go to list, start, stop and reload systemd services from the browser. It runs as its own unprivileged user, and polkit limits which services it can touch.

The command is called `pswp`, after the old name of the project.

> **Status: it works, but I don't use it day to day.** Doing it by hand is still more comfortable for me. I built it to learn Go, contexts above all, and it did that job. See [Status and next steps](#status-and-next-steps).

## How it works

```mermaid
flowchart LR
    browser[Browser] -->|HTTP, session cookie| pswp[pswp]
    pswp -->|D-Bus| systemd[systemd]
    systemd -->|asks for permission| polkit[polkit]
```

- **Routes** use the method and path patterns that `http.ServeMux` has since Go 1.22. There are two muxes, one public and one behind the login, so a new page is protected unless it is registered on the public one.
- **Templates** are `html/template` files, parsed once at startup and kept in memory.
- **The list of services** is requested from systemd over D-Bus each time the page loads. The page does not refresh itself.
- **Actions** are `POST` requests. The action is part of the route, and the unit name has to look like `something.service`. The panel asks systemd to queue the job and waits up to 30 s for the signal that says how it ended. The request context goes down to the D-Bus call.

The only direct dependencies are [go-systemd](https://github.com/coreos/go-systemd) and [godbus](https://github.com/godbus/dbus).

## Try it without installing

You need Go 1.26.4 or later and a Linux machine with systemd. Run everything from the root of the repository, because the templates are read from `ui/`.

```bash
git clone https://github.com/JavierNIS/systemd-web-panel
cd systemd-web-panel
go build -o pswp ./src/
cp config.example.json config.json
read -rsp 'Password: ' p; printf '%s\n' "$p" | ./pswp -hash-password; unset p
```

Paste the line it prints as `password_hash` in `config.json`, which git ignores, and start it:

```bash
./pswp -config config.json
```

The panel is at <http://127.0.0.1:16767>. You will see the services of your machine, but the buttons answer "Not authorized", because the polkit rule comes with the installer.

## Install

`install.sh` also needs polkit 0.106 or later, and `go` in the `PATH` of root. I tested it on Fedora 44 with systemd 259, in a container.

```bash
sudo ./install.sh --units nginx.service,postgresql.service
```

It runs the tests, builds the binary, asks for a password and installs:

| What | Where |
| --- | --- |
| Binary and templates | `/opt/pswp` |
| Configuration | `/etc/pswp/config.json` |
| polkit rule | `/etc/polkit-1/rules.d/50-pswp.rules` |
| Service | `/etc/systemd/system/pswp.service` |
| System user `pswp` | `/etc/sysusers.d/pswp.conf` |

Run it again to update. It keeps the configuration and the list of services, unless you pass `--units` again. `--uninstall` removes everything but the configuration, and `--uninstall --purge` removes that too. `--help` lists the other options.

### Configuration

| Key | Default | Meaning |
| --- | --- | --- |
| `listen_addr` | `127.0.0.1:16767` | Address and port to listen on |
| `password_hash` | none | Output of `pswp -hash-password`. The panel does not start without it |
| `session_ttl_minutes` | `480` | How long a session lasts |
| `secure_cookie` | `false` | Set it to `true` when there is HTTPS in front |
| `docker_enabled` | `false` | Shows the containers page |

Restart the service after changing it. By default the panel only listens on the machine itself. To open it from another one, put a reverse proxy with HTTPS in front, or use an SSH tunnel:

```bash
ssh -L 16767:127.0.0.1:16767 user@server
```

## Security model

**Permissions.** The service runs as `pswp`, without root, and polkit decides what that user can do. With `--units` it can start, stop and reload those services and nothing else. The alternative is `--all-units`, and that makes `pswp` equivalent to root: the same polkit permission also covers creating new units, and those run as root. The installer asks you to choose one of the two.

**Installer.** `install.sh` needs root for everything it does, including building the binary and running the tests. Read it before you run it.

**Login.** There is one account, with a password and no user name. The password is stored as PBKDF2-HMAC-SHA256 with 600,000 iterations and a random salt. After three failures from the same address the answers get slower, up to 5 s, and each address gets one attempt at a time.

**Sessions.** The cookie holds a random 32-byte token and is `HttpOnly` and `SameSite=Strict`. Sessions live in memory for 8 hours by default, so a restart closes them all. Logging out revokes the session on the server.

**CSRF.** Every `POST` goes through `http.CrossOriginProtection`, which rejects the ones a browser sends from another origin.

**Transport.** The panel speaks plain HTTP. Without HTTPS or a tunnel, the password and the cookie travel in the clear.

**Sandbox.** The systemd unit runs with a read-only file system, no capabilities and a system call filter. That limits the process itself, not what it can ask systemd to do.

## Limitations

- **Docker is half done.** The page only lists containers, and I have not decided how to give it permission. For now `--with-docker` adds `pswp` to the `docker` group, which is equivalent to root, so it is off by default. I have only tested it against a fake `docker` command, not a real daemon.
- **Tests cover about 61% of the code.** Nothing that talks to systemd is covered, because it needs a real system bus and a polkit rule, and that is hard to reproduce in CI. I tested that part by installing the panel in a container.
- It only shows the services that systemd has loaded, so a stopped one may not appear. It cannot restart, enable or disable them, or show their logs.
- After an action you have to reload the page to see the new state in the table.
- Services in `--units` have to keep existing. If you uninstall one, run `install.sh` again without it, because `pswp` could create a unit with that name and run it as root.
- Behind a reverse proxy all clients share the login limit, so someone trying passwords can slow you down too.
- `--reset-password` writes the whole configuration again with default values, including `secure_cookie`.

## Status and next steps

The systemd part does what I wanted. What is left:

- [ ] Make `--reset-password` change the password and nothing else
- [ ] Decide the permission model for Docker

I have also thought about a small core with optional plugins, where Docker would be one of them. It is only an idea and I have no plans to build it.

## About the commit history

The history has four commits from June and July 2026 and the rest on a single day in December. This is why:

- I wrote the panel in a private repository called `portable-server-web-panel`. The first four commits are the originals, with their dates and messages.
- I searched them for credentials, addresses and files that should not be public before publishing, and there were none, so nothing was removed. They still have the old name, and the title of the page is in Spanish.
- The December commits get the project ready to be public: the new name, fixes to the installer and the login, comments translated to English, the license and this README.

## License

[MIT](LICENSE)
