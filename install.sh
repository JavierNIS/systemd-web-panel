#!/usr/bin/env bash
#
# install.sh: install the systemd web panel as a system service.
#
# What this does, and why it needs root exactly once:
#
#   1. Creates an unprivileged system user (pswp) for the daemon to run as.
#   2. Installs a polkit rule for that user, and only that user. With --units
#      it can start, stop and reload the listed units. With --all-units it can
#      manage every unit, which is equivalent to root: see the polkit section.
#   3. Installs a sandboxed systemd unit so the panel starts at boot.
#
# The daemon itself never runs as root. Root is needed here because
# /etc/polkit-1, /etc/systemd/system and useradd all live on the privileged
# side of the system; after this script finishes, nothing the panel does
# requires it.
#
# Re-running is safe: an existing config (and therefore an existing password)
# is preserved unless --reset-password is passed, and an existing polkit rule
# is preserved unless --units or --all-units is passed.

set -euo pipefail

SERVICE_USER="pswp"
INSTALL_DIR="/opt/pswp"
CONFIG_DIR="/etc/pswp"
CONFIG_FILE="${CONFIG_DIR}/config.json"
POLKIT_RULE="/etc/polkit-1/rules.d/50-pswp.rules"
SYSUSERS_FILE="/etc/sysusers.d/pswp.conf"
UNIT_FILE="/etc/systemd/system/pswp.service"

DEFAULT_LISTEN_ADDR="127.0.0.1:16767"
LISTEN_ADDR=""
ALLOWED_UNITS=""
UNIT_SCOPE=""
WITH_DOCKER=0
RESET_PASSWORD=0
UNINSTALL=0
PURGE=0
ASSUME_YES=0
SKIP_TESTS=0

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

die() { printf 'error: %s\n' "$*" >&2; exit 1; }
info() { printf '  %s\n' "$*"; }
step() { printf '\n==> %s\n' "$*"; }

usage() {
	# Unquoted heredoc: the text interpolates ${CONFIG_DIR} and friends, so
	# --help always names the real paths rather than placeholders.
	cat <<EOF
Usage: sudo ./install.sh --units a.service,b.service [options]
       sudo ./install.sh --all-units [options]

A first install needs one of these two. A reinstall without them keeps the
polkit rule that is already there.

  --units a.service,b.service   Let the panel start, stop and reload these
                                units and nothing else. They must exist.
  --all-units                   Let the panel manage every unit. This makes
                                the ${SERVICE_USER} user equivalent to root.

Options:
  --listen ADDR                 Address to bind. Default ${DEFAULT_LISTEN_ADDR},
                                i.e. reachable only through a local reverse
                                proxy. Use 0.0.0.0:16767 to expose directly.
                                Only applies when the config is written, so
                                not on a reinstall that keeps it.
  --with-docker                 Add the service user to the docker group so
                                the Docker page works. See the warning this
                                prints: the docker group is root-equivalent.
  --reset-password              Prompt for a new password even if a config
                                file already exists. This writes the whole
                                config again, with default values.
  --skip-tests                  Do not run the test suite before installing.
                                Only use this if you already know the suite
                                passes on this checkout.

  --uninstall                   Remove everything this script installed:
                                the service, the polkit rule, the install
                                directory and the service user. Keeps
                                ${CONFIG_DIR} so a reinstall does not lose
                                the password.
  --purge                       With --uninstall, also delete ${CONFIG_DIR}.
  -y, --yes                     Do not ask for confirmation.
  -h, --help                    Show this help.
EOF
}

# ---------------------------------------------------------------------------
# Argument parsing
# ---------------------------------------------------------------------------

while [[ $# -gt 0 ]]; do
	case "$1" in
		--units)
			[[ -n "${2:-}" ]] || die "--units needs a comma-separated list of units"
			[[ "$UNIT_SCOPE" != "all" ]] || die "--units and --all-units are mutually exclusive"
			UNIT_SCOPE="list"; ALLOWED_UNITS="$2"; shift 2 ;;
		--all-units)
			[[ "$UNIT_SCOPE" != "list" ]] || die "--units and --all-units are mutually exclusive"
			UNIT_SCOPE="all"; shift ;;
		--listen)         LISTEN_ADDR="${2:-}"; shift 2 ;;
		--with-docker)    WITH_DOCKER=1; shift ;;
		--reset-password) RESET_PASSWORD=1; shift ;;
		--skip-tests)     SKIP_TESTS=1; shift ;;
		--uninstall)      UNINSTALL=1; shift ;;
		--purge)          PURGE=1; shift ;;
		-y|--yes)         ASSUME_YES=1; shift ;;
		-h|--help)        usage; exit 0 ;;
		*)                die "unknown option: $1 (try --help)" ;;
	esac
done

# Argument validation before the privilege check, so a misuse is reported as
# a misuse rather than sending someone off to re-run the same wrong command
# under sudo.
if [[ $PURGE -eq 1 && $UNINSTALL -eq 0 ]]; then
	die "--purge only makes sense together with --uninstall"
fi

[[ $EUID -eq 0 ]] || die "must be run as root (try: sudo $0 $*)"

# ---------------------------------------------------------------------------
# Uninstall
# ---------------------------------------------------------------------------

confirm() {
	[[ $ASSUME_YES -eq 1 ]] && return 0
	local reply
	read -rp "  Proceed? [y/N] " reply
	[[ "$reply" == [yY] || "$reply" == [yY][eE][sS] ]]
}

uninstall() {
	step "Uninstalling"

	cat <<EOF
  This will remove:
    - the pswp.service unit (stopped and disabled first)
    - ${POLKIT_RULE}
    - ${INSTALL_DIR}
    - ${SYSUSERS_FILE} and the '${SERVICE_USER}' user
EOF
	if [[ $PURGE -eq 1 ]]; then
		echo "    - ${CONFIG_DIR} (including the password hash)"
	else
		echo "  Keeping ${CONFIG_DIR} (pass --purge to remove it too)."
	fi
	echo

	confirm || die "aborted"

	# Order matters: stop the service before removing the user it runs as,
	# and before removing the binary it is executing.
	if systemctl list-unit-files pswp.service &>/dev/null; then
		systemctl disable --now pswp.service 2>/dev/null || true
		info "stopped and disabled pswp.service"
	fi

	# Each removal is guarded so that uninstalling a partial or already
	# removed install still exits 0. This has to be safe to re-run after a
	# failed install, which is exactly when it is most needed.
	if [[ -f "$UNIT_FILE" ]]; then
		rm -f "$UNIT_FILE"
		systemctl daemon-reload
		info "removed ${UNIT_FILE}"
	fi

	# Written as if-blocks rather than `[[ ... ]] && cmd`: under `set -e` that
	# idiom is a trap, since a false test makes the whole list return non-zero.
	if [[ -f "$POLKIT_RULE" ]]; then
		rm -f "$POLKIT_RULE"
		info "removed ${POLKIT_RULE}"
	fi

	if [[ -d "$INSTALL_DIR" ]]; then
		rm -rf "$INSTALL_DIR"
		info "removed ${INSTALL_DIR}"
	fi

	if [[ -f "$SYSUSERS_FILE" ]]; then
		rm -f "$SYSUSERS_FILE"
		info "removed ${SYSUSERS_FILE}"
	fi

	if id "$SERVICE_USER" &>/dev/null; then
		# --force because the home directory (INSTALL_DIR) is already gone by
		# now, which userdel would otherwise treat as an error.
		userdel --force "$SERVICE_USER" 2>/dev/null || true
		info "removed user ${SERVICE_USER}"
	fi

	if [[ $PURGE -eq 1 && -d "$CONFIG_DIR" ]]; then
		rm -rf "$CONFIG_DIR"
		info "removed ${CONFIG_DIR}"
	fi

	printf '\nDone. Nothing from this installer remains%s.\n\n' \
		"$([[ $PURGE -eq 0 && -d "$CONFIG_DIR" ]] && echo " except ${CONFIG_DIR}")"
}

if [[ $UNINSTALL -eq 1 ]]; then
	uninstall
	exit 0
fi

# ---------------------------------------------------------------------------
# Preflight
# ---------------------------------------------------------------------------

step "Checking prerequisites"

command -v systemctl >/dev/null || die "systemctl not found; this installer targets systemd hosts"
command -v go >/dev/null        || die "go toolchain not found; needed to build the panel"

# polkit only understands JavaScript rules from 0.106 onward. On anything
# older the rule file below is silently ignored, which would look exactly
# like the panel being broken, better to refuse now with a clear reason.
if command -v pkaction >/dev/null; then
	polkit_version="$(pkaction --version | awk '{print $NF}')"
	info "polkit ${polkit_version}"
	if [[ "$(printf '%s\n0.106\n' "$polkit_version" | sort -V | head -1)" != "0.106" ]]; then
		die "polkit ${polkit_version} is too old for JavaScript rules (need >= 0.106)"
	fi
else
	printf '  warning: pkaction not found; cannot verify polkit supports .rules files\n' >&2
fi

# These two directories are created by the polkit and systemd packages
# themselves, unlike /etc/sysusers.d which this script creates below. That
# asymmetry is deliberate: their absence means the package is missing or
# broken, and creating them here would paper over that with a directory whose
# ownership we would have to guess at.
#
# Guessing is specifically dangerous for the polkit one. polkitd drops
# privileges to an unprivileged user and the shipped directory is 0750
# root:polkitd; create it as root:root and polkitd cannot read it, so the rule
# below never loads and the panel looks broken for no visible reason. Widening
# it to 0755 to avoid that would publish the authorization policy instead.
for d in "$(dirname "$POLKIT_RULE")" "$(dirname "$UNIT_FILE")"; do
	if [[ ! -d "$d" ]]; then
		die "${d} does not exist; expected the polkit/systemd packages to provide it"
	fi
done

# Part of the systemd package, but checked by name because the service user is
# created with it and a clear failure here beats a "command not found" midway
# through writing to /etc.
command -v systemd-sysusers >/dev/null \
	|| die "systemd-sysusers not found; needed to create the '${SERVICE_USER}' user"

case "$UNIT_SCOPE" in
list)
	IFS=',' read -ra _units <<<"$ALLOWED_UNITS"
	for u in "${_units[@]}"; do
		# Reject anything that is not a plain unit name before it reaches the
		# polkit rule. Those names are interpolated into a JavaScript source
		# file, so a name containing a quote or a brace could otherwise close
		# the string literal and rewrite the authorization logic itself.
		[[ "$u" =~ ^[a-zA-Z0-9:_.@-]+\.service$ ]] \
			|| die "invalid unit name: '${u}' (expected something like nginx.service)"
		# A unit that does not exist is a hole, not a harmless typo: systemd
		# would let the service user define it as a transient unit, and
		# transient units run as root.
		systemctl cat -- "$u" &>/dev/null \
			|| die "unit ${u} does not exist on this host"
	done
	info "restricting to ${#_units[@]} unit(s)"
	;;
all)
	info "--all-units given: the panel will be able to manage any unit"
	;;
*)
	[[ -f "$POLKIT_RULE" ]] \
		|| die "choose what the panel can manage: --units a.service,b.service or --all-units"
	info "keeping the existing polkit rule"
	;;
esac

# ---------------------------------------------------------------------------
# Build
# ---------------------------------------------------------------------------

step "Building"

[[ -d "${REPO_ROOT}/src" ]] || die "no src/ directory next to this script"

# Run the suite before touching the system, not after. By the time this
# script is finished it has created a user, granted it polkit privileges and
# enabled a boot service; discovering a broken build at that point means
# unwinding all of it. Tests are cheap (about a second) compared to that.
#
# vet is included because it catches a class of mistake the compiler does
# not - a mutex copied by value, a context whose cancel is dropped - and
# both of those live in the D-Bus client this panel depends on.
if [[ $SKIP_TESTS -eq 1 ]]; then
	info "skipping tests (--skip-tests)"
else
	info "running go vet"
	( cd "$REPO_ROOT" && go vet ./src/ ) \
		|| die "go vet failed; refusing to install (override with --skip-tests)"

	info "running test suite"
	# Not -race: that triples the runtime for a gate meant to be quick, and
	# CI already runs the race detector on every push.
	( cd "$REPO_ROOT" && go test -v ./src/ ) \
		|| die "tests failed; refusing to install (override with --skip-tests)"
fi

# CGO_ENABLED=0 keeps the binary self-contained, with no dependency on the
# libc of the host it runs on.
( cd "$REPO_ROOT" && CGO_ENABLED=0 go build -o "${REPO_ROOT}/pswp" ./src/ )
info "built ${REPO_ROOT}/pswp"

# ---------------------------------------------------------------------------
# Service user
# ---------------------------------------------------------------------------

step "Creating service user '${SERVICE_USER}'"

# sysusers.d rather than a raw useradd: it is declarative, idempotent by
# design, and leaves a file behind that documents where the user came from.
#
# The directory is created rather than assumed. /etc/sysusers.d is a documented
# search path, but upstream systemd never creates it: tmpfiles.d/meson.build
# calls install_emptydir(sysconfdir/'tmpfiles.d') and sysusers.d/meson.build has
# no equivalent, so /etc/tmpfiles.d ships and /etc/sysusers.d does not. It only
# appears if a distro adds it or an admin has already dropped a file there.
install -d -m 0755 -o root -g root "$(dirname "$SYSUSERS_FILE")"

cat >"$SYSUSERS_FILE" <<EOF
# Created by the systemd web panel installer.
u ${SERVICE_USER} - "systemd web panel" ${INSTALL_DIR}
EOF
systemd-sysusers "$SYSUSERS_FILE"
info "user ${SERVICE_USER} present (uid $(id -u "$SERVICE_USER"))"

if [[ $WITH_DOCKER -eq 1 ]]; then
	if ! getent group docker >/dev/null; then
		die "--with-docker given but there is no docker group on this host"
	fi
	usermod -aG docker "$SERVICE_USER"
	cat >&2 <<EOF

  WARNING: ${SERVICE_USER} is now in the docker group.

  That group is effectively root: anyone who can talk to the Docker socket
  can start a container that bind-mounts / and write anywhere. The polkit
  rule below still applies to systemd, but it is no longer the boundary
  it would otherwise be, because a compromise of the panel can reach root
  through Docker regardless.

EOF
fi

# ---------------------------------------------------------------------------
# Files
# ---------------------------------------------------------------------------

step "Installing to ${INSTALL_DIR}"

install -d -m 0755 "$INSTALL_DIR"
install -m 0755 "${REPO_ROOT}/pswp" "${INSTALL_DIR}/pswp"

# The templates are read at startup with paths relative to WorkingDirectory,
# so ui/ has to sit next to the binary.
rm -rf "${INSTALL_DIR}/ui"
cp -r "${REPO_ROOT}/ui" "${INSTALL_DIR}/ui"
chown -R root:root "$INSTALL_DIR"
info "binary and ui/ installed (owned by root, read-only to the service)"

# ---------------------------------------------------------------------------
# Config
# ---------------------------------------------------------------------------

step "Configuring"

install -d -m 0750 -o root -g "$SERVICE_USER" "$CONFIG_DIR"

# config_value KEY prints the value of a string or boolean key of the config
# file. The file is flat JSON, so this does not need a JSON parser.
config_value() {
	sed -nE "s/.*\"$1\"[[:space:]]*:[[:space:]]*\"?([^\",}]*)\"?.*/\1/p" "$CONFIG_FILE"
}

if [[ -f "$CONFIG_FILE" && $RESET_PASSWORD -eq 0 ]]; then
	info "${CONFIG_FILE} already exists, keeping it (use --reset-password to change the password)"

	# From here on the messages have to describe the address the service will
	# really use, which is the one in the file and not the one in the flag.
	requested_addr="$LISTEN_ADDR"
	LISTEN_ADDR="$(config_value listen_addr)"
	LISTEN_ADDR="${LISTEN_ADDR:-$DEFAULT_LISTEN_ADDR}"
	if [[ -n "$requested_addr" && "$requested_addr" != "$LISTEN_ADDR" ]]; then
		printf '  warning: --listen %s ignored, the config says %s. Edit %s to change it.\n' \
			"$requested_addr" "$LISTEN_ADDR" "$CONFIG_FILE" >&2
	fi
else
	LISTEN_ADDR="${LISTEN_ADDR:-$DEFAULT_LISTEN_ADDR}"

	# Read with -s so the password is never echoed, and pipe it into the
	# binary rather than passing it as an argument: an argument would be
	# visible in ps output to every user on the box.
	read -rsp "  New panel password: " password; echo
	read -rsp "  Confirm: " password_confirm; echo
	[[ "$password" == "$password_confirm" ]] || die "passwords do not match"
	[[ -n "$password" ]] || die "password must not be empty"

	hash="$(printf '%s\n' "$password" | "${INSTALL_DIR}/pswp" -hash-password)"
	unset password password_confirm

	umask 077
	cat >"$CONFIG_FILE" <<EOF
{
  "listen_addr": "${LISTEN_ADDR}",
  "password_hash": "${hash}",
  "session_ttl_minutes": 480,
  "secure_cookie": false,
  "docker_enabled": $([[ $WITH_DOCKER -eq 1 ]] && echo true || echo false)
}
EOF
	chown root:"$SERVICE_USER" "$CONFIG_FILE"
	chmod 0640 "$CONFIG_FILE"
	info "wrote ${CONFIG_FILE} (root:${SERVICE_USER}, 0640)"
fi

# ---------------------------------------------------------------------------
# polkit rule
# ---------------------------------------------------------------------------

step "Installing polkit rule"

# This is the whole reason the panel does not need root. systemd asks polkit
# whether the calling user may manage units; without this file the answer for
# an unprivileged user is "only after typing an admin password", which is
# exactly the interactive prompt a headless daemon cannot answer.
#
# The action covers more than starting and stopping services. It also covers
# creating transient units (what systemd-run does), and those run as root
# unless told otherwise. A list of existing units closes that door, because
# systemd refuses to redefine a unit that already has a file. Filtering by verb
# alone would not, since creating a transient unit is also reported as "start".
if [[ -z "$UNIT_SCOPE" ]]; then
	info "kept ${POLKIT_RULE}"
else
	{
		echo "// Installed by the systemd web panel installer."
		echo "// Grants ${SERVICE_USER} the right to manage units without a password."
		echo "polkit.addRule(function(action, subject) {"
		echo "    if (action.id !== \"org.freedesktop.systemd1.manage-units\") {"
		echo "        return;"
		echo "    }"
		echo "    if (subject.user !== \"${SERVICE_USER}\") {"
		echo "        return;"
		echo "    }"

		if [[ "$UNIT_SCOPE" == "list" ]]; then
			echo "    var units = ["
			for u in "${_units[@]}"; do
				echo "        \"${u}\","
			done
			echo "    ];"
			echo "    var verbs = [\"start\", \"stop\", \"reload\"];"
			echo "    if (units.indexOf(action.lookup(\"unit\")) === -1 ||"
			echo "        verbs.indexOf(action.lookup(\"verb\")) === -1) {"
			echo "        return;"
			echo "    }"
		fi

		echo "    return polkit.Result.YES;"
		echo "});"
	} >"$POLKIT_RULE"

	chmod 0644 "$POLKIT_RULE"
	info "wrote ${POLKIT_RULE}"
fi

if [[ "$UNIT_SCOPE" == "all" ]]; then
	cat >&2 <<EOF

  WARNING: ${SERVICE_USER} can now manage every unit, including new ones.

  That is effectively root: anyone who gets code execution inside the panel
  can ask systemd to run a command as root. Use --units to avoid it.

EOF
fi

# ---------------------------------------------------------------------------
# systemd unit
# ---------------------------------------------------------------------------

step "Installing systemd unit"

# The sandboxing below is not decoration. The panel is reachable over the
# network and can stop services, so the assumption is that it will eventually
# have a bug worth exploiting; these directives bound what an attacker who
# gets code execution inside it can reach. They do not cover what systemd does
# on its behalf over D-Bus: that boundary is the polkit rule above.
cat >"$UNIT_FILE" <<EOF
[Unit]
Description=systemd web panel
Documentation=https://github.com/JavierNIS/systemd-web-panel
# The panel talks to systemd over the system bus, so there is no point
# starting before it exists.
After=network-online.target dbus.service
Wants=network-online.target
Requires=dbus.service

[Service]
Type=simple
User=${SERVICE_USER}
Group=${SERVICE_USER}
WorkingDirectory=${INSTALL_DIR}
ExecStart=${INSTALL_DIR}/pswp -config ${CONFIG_FILE}
Restart=on-failure
RestartSec=5s

# sandboxing
# No path to gaining privileges, even via a setuid binary.
NoNewPrivileges=yes
CapabilityBoundingSet=
AmbientCapabilities=

# The whole filesystem is read-only to this service; it only ever reads its
# own config and templates.
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes

ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
ProtectHostname=yes
ProtectProc=invisible

# AF_UNIX is required: that is how it reaches the D-Bus system socket.
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
RemoveIPC=yes

SystemCallFilter=@system-service
SystemCallErrorNumber=EPERM
SystemCallArchitectures=native
$(if [[ $WITH_DOCKER -eq 1 ]]; then
	echo "# Connecting to a unix socket needs write access to it, which"
	echo "# ProtectSystem=strict would otherwise deny."
	echo "ReadWritePaths=/run/docker.sock"
fi)

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
info "wrote ${UNIT_FILE}"

# ---------------------------------------------------------------------------
# Start
# ---------------------------------------------------------------------------

step "Starting"

# restart rather than enable --now, which does nothing to a service that is
# already running and would leave the old binary in place after a reinstall.
systemctl enable pswp.service
systemctl restart pswp.service
sleep 1

if systemctl is-active --quiet pswp.service; then
	info "pswp.service is running on ${LISTEN_ADDR}"
else
	printf '\n' >&2
	systemctl --no-pager --full status pswp.service >&2 || true
	die "pswp.service failed to start (see status above)"
fi

cat <<EOF

Done.

  Panel:   http://${LISTEN_ADDR}/
  Config:  ${CONFIG_FILE}
  Logs:    journalctl -u pswp.service -f

EOF

if [[ "$LISTEN_ADDR" == 127.0.0.1:* || "$LISTEN_ADDR" == localhost:* ]]; then
	cat <<EOF
  Bound to loopback, so it is not reachable from the network yet. Put a
  reverse proxy in front to terminate TLS, then set "secure_cookie": true
  in ${CONFIG_FILE} and restart - the session cookie will then be withheld
  by the browser on plain HTTP.

EOF
else
	cat <<EOF
  WARNING: bound to ${LISTEN_ADDR}, which is reachable from the network,
  and the panel speaks plain HTTP. Session cookies and passwords cross the
  wire in cleartext. Put TLS in front of it before using this anywhere you
  do not fully control.

EOF
fi
