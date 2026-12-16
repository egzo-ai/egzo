#!/bin/sh
# Prepare a fresh CI runner to be one reference platform of the specs (specs/README.md). The runner is a throwaway VM, so it
# is changed freely: nothing here is meant for a developer machine.
#
#   scripts/ci-engine.sh docker | docker-gvisor | docker-sysbox | docker-kata | podman | podman-rootless
#
# Docker and Podman come with the runner image; this installs gVisor or sysbox as Docker's default runtime, or Kata as a runtime besides
# it, and starts the Podman API socket the platform names. For podman-rootless the socket's directory is exported through $GITHUB_ENV, as the specs look for it there.
set -eu

# The gVisor release docker-gvisor installs: a dated release of https://github.com/google/gvisor/releases, without its "release-"
# prefix. scripts/bump-pins.sh proposes the newest one weekly, so a gVisor release that breaks the platform fails its bump pull
# request instead of every run on main.
GVISOR_VERSION=20261207.3

# The sysbox release docker-sysbox installs (https://github.com/nestybox/sysbox/releases) and the SHA-256 of its two packages,
# the digests GitHub publishes for the release's assets. scripts/bump-pins.sh proposes the newest release weekly, with its sums.
SYSBOX_VERSION=0.7.2
SYSBOX_SHA256_AMD64=50cde0e1124c2f028792ca66ab6b3949730ec38768dca1ef93d669802275ddd9
SYSBOX_SHA256_ARM64=b565c1ae4fbd4df4892e771edf121e4308db5b4699402b45768d00cda52ea2e9

# The Kata release docker-kata installs (https://github.com/kata-containers/kata-containers/releases) and the SHA-256 GitHub publishes
# for its static amd64 archive. scripts/bump-pins.sh proposes the newest release weekly, with its sum.
KATA_VERSION=4.4.0
KATA_SHA256_AMD64=ccbc0cbc591089d0c57012b78da64b23ef43e0bac0f869dc7bfebe8588c33986

# The specs' test registry on localhost:5000 speaks plain HTTP. Docker trusts localhost for that, Podman does not.
insecure_test_registry() {
	sudo mkdir -p /etc/containers/registries.conf.d
	printf '[[registry]]\nlocation = "localhost:5000"\ninsecure = true\n' | sudo tee /etc/containers/registries.conf.d/50-spec-registry.conf
}

# EXPERIMENT (not for main): a clean install of the newest upstream Podman stack in place of the runner's Podman 5.7.0.
# The runner image ships Podman, buildah, skopeo, crun, conmon, netavark, aardvark-dns and their configuration (containers-common)
# from Ubuntu: they are purged with that configuration, so nothing of 5.7 is left for the new versions to trip on. Then:
# - Podman is built from its release tag with the default build tags (systemd, apparmor, seccomp, sqlite), as a distribution would,
#   with the Go that actions/setup-go installed for egzo, and installed under /usr/local;
# - netavark, aardvark-dns, conmon and crun are their upstream release binaries, checked against the sums GitHub publishes;
# - Ubuntu's passt (pasta), catatonit and uidmap stay: no upstream binaries, and they are not part of the 5.7 stack;
# - the configuration is Podman's built-in defaults (netavark with nftables, overlay storage, the default seccomp profile), plus a
#   registries.conf for short names and a policy.json, which Podman needs to pull;
# - AppArmor: Ubuntu restricts unprivileged user namespaces to programs whose profile allows them, and its podman profile names
#   /usr/bin/podman only, so /usr/local/bin/podman and crun get a profile of their own, like Ubuntu's.
PODMAN_VERSION=v6.2.1
NETAVARK_VERSION=v2.1.0
NETAVARK_SHA256=39fb540daf7578a793510b27b592b10f17b5d9aa3b07bc5c3f40881f12d590bd
AARDVARK_VERSION=v2.1.0
AARDVARK_SHA256=a7bc5252ee0e083f3f46d5bb9dc5f0abdbaa31a70a5a19012412dc8055ac2976
CONMON_VERSION=v2.2.1
CONMON_SHA256=1d97294c14c43d477e0a0826e9cd0f2a2af373ddfafe6f10252e8a3c43f32be6
CRUN_VERSION=1.31
CRUN_SHA256=8cacae171bb0e5f9e275adac2eeb2c6ec8c69fdedff7b008eadd8cdd25b0d349

fetch_checked() { # url sha256 destination
	curl -fsSL -o "$3" "$1"
	echo "$2  $3" | sha256sum -c -
}

install_latest_podman() {
	echo "before: $(command -v podman) $(podman --version)"
	export DEBIAN_FRONTEND=noninteractive
	purge=""
	for pkg in podman podman-docker buildah skopeo crun conmon netavark aardvark-dns containers-common golang-github-containers-common golang-github-containers-image; do
		if dpkg-query -W -f='${Status}' "$pkg" 2>/dev/null | grep -q "install ok installed"; then purge="$purge $pkg"; fi
	done
	echo "purging:$purge"
	# shellcheck disable=SC2086 # a list of package names
	[ -z "$purge" ] || sudo apt-get purge -y $purge
	sudo rm -rf /etc/containers /usr/share/containers /var/lib/containers /run/containers "$HOME/.config/containers" "$HOME/.local/share/containers"
	hash -r 2>/dev/null || true
	if command -v podman crun conmon >/dev/null 2>&1; then echo "left after the purge: $(command -v podman crun conmon)" >&2; exit 1; fi

	sudo apt-get update -q
	sudo apt-get install -y -q --no-install-recommends make gcc pkg-config libseccomp-dev libsystemd-dev libapparmor-dev \
		libgpgme-dev libsqlite3-dev passt catatonit uidmap
	dir=$(mktemp -d)
	git clone -q --depth 1 --branch "$PODMAN_VERSION" https://github.com/containers/podman.git "$dir/podman"
	(cd "$dir/podman" && go version && make podman rootlessport quadlet)
	"$dir/podman/bin/podman" --version
	# What `make install.bin PREFIX=/usr/local` installs, without running make as root (whose PATH has no Go).
	sudo install -d -m 755 /usr/local/bin /usr/local/libexec/podman
	sudo install -m 755 "$dir/podman/bin/podman" /usr/local/bin/podman
	sudo install -m 755 "$dir/podman/bin/rootlessport" "$dir/podman/bin/quadlet" /usr/local/libexec/podman/
	fetch_checked "https://github.com/containers/netavark/releases/download/$NETAVARK_VERSION/netavark.gz" "$NETAVARK_SHA256" "$dir/netavark.gz"
	fetch_checked "https://github.com/containers/aardvark-dns/releases/download/$AARDVARK_VERSION/aardvark-dns.gz" "$AARDVARK_SHA256" "$dir/aardvark-dns.gz"
	gunzip "$dir/netavark.gz" "$dir/aardvark-dns.gz"
	sudo install -m 755 "$dir/netavark" "$dir/aardvark-dns" /usr/local/libexec/podman/
	fetch_checked "https://github.com/containers/conmon/releases/download/$CONMON_VERSION/conmon.amd64" "$CONMON_SHA256" "$dir/conmon"
	sudo install -m 755 "$dir/conmon" /usr/local/libexec/podman/conmon
	fetch_checked "https://github.com/containers/crun/releases/download/$CRUN_VERSION/crun-$CRUN_VERSION-linux-amd64" "$CRUN_SHA256" "$dir/crun"
	sudo install -m 755 "$dir/crun" /usr/local/bin/crun
	rm -rf "$dir"

	sudo install -d -m 755 /etc/containers
	printf 'unqualified-search-registries = ["docker.io"]\n' | sudo tee /etc/containers/registries.conf
	printf '{"default": [{"type": "insecureAcceptAnything"}]}\n' | sudo tee /etc/containers/policy.json

	for program in podman crun; do
		printf 'abi <abi/4.0>,\ninclude <tunables/global>\nprofile egzo-ci-%s /usr/local/bin/%s flags=(unconfined) {\n  userns,\n}\n' "$program" "$program" |
			sudo tee "/etc/apparmor.d/egzo-ci-$program" >/dev/null
		sudo apparmor_parser -r "/etc/apparmor.d/egzo-ci-$program"
	done

	hash -r 2>/dev/null || true
	echo "after: $(command -v podman) $(podman --version); sudo: $(sudo sh -c 'command -v podman')"
	/usr/local/libexec/podman/netavark --version
	/usr/local/libexec/podman/aardvark-dns --version
	/usr/local/libexec/podman/conmon --version | head -1
	crun --version | head -1
}

platform=${1:?usage: ci-engine.sh docker|docker-gvisor|docker-sysbox|docker-kata|podman|podman-rootless}

case "$platform" in
docker)
	docker version
	;;
docker-gvisor)
	# https://gvisor.dev/docs/user_guide/install/ : one archive per architecture, checked against its published sum, with
	# runsc and its containerd shim somewhere inside
	case $(uname -m) in aarch64 | arm64) arch=aarch64 ;; *) arch=x86_64 ;; esac
	url=https://storage.googleapis.com/gvisor/releases/release/$GVISOR_VERSION/$arch
	tmp=$(mktemp -d)
	(
		cd "$tmp"
		curl -fsSL -O "$url/gvisor.tar.bz2" -O "$url/gvisor.tar.bz2.sha512"
		sha512sum -c gvisor.tar.bz2.sha512
		mkdir x
		tar -xjf gvisor.tar.bz2 -C x
		find x -type f | head -20
		for binary in runsc containerd-shim-runsc-v1; do
			found=$(find x -type f -name "$binary" | head -1)
			[ -n "$found" ] || { echo "$binary is not in the gVisor archive" >&2; exit 1; }
			sudo install -m 0755 "$found" /usr/local/bin/"$binary"
		done
		# runsc looks for its sidecar binaries in gvisor-bin/ next to itself; without them `runsc install` downloads them, which
		# gVisor says will stop working (gvisor.dev/issue/13718). Releases before late 2026 have no gvisor-bin/.
		sidecars=$(dirname "$(find x -type f -name runsc | head -1)")/gvisor-bin
		if [ -d "$sidecars" ]; then
			sudo rm -rf /usr/local/bin/gvisor-bin
			sudo cp -r "$sidecars" /usr/local/bin/gvisor-bin
			sudo chmod -R 0755 /usr/local/bin/gvisor-bin
		fi
	)
	rm -rf "$tmp"
	# registers the runtime `runsc` in /etc/docker/daemon.json and makes it the engine's default: a template
	# that names no runtime, and every container of egzo's own, runs under it, so gVisor is what the host is
	# --host-uds=open: the link sidecar connects to the engine's socket, bind-mounted into it, which gVisor refuses by default (docs/gvisor.md)
	# --network=host: gVisor's own network stack cannot reach Docker's embedded DNS (127.0.0.11), so no container name resolves in it;
	# the sandbox then uses the container's kernel network stack, which weakens gVisor's network isolation (docs/gvisor.md)
	sudo runsc install -- --network=host --host-uds=open
	sudo jq '. + {"default-runtime": "runsc"}' /etc/docker/daemon.json | sudo tee /etc/docker/daemon.json.new
	sudo mv /etc/docker/daemon.json.new /etc/docker/daemon.json
	sudo systemctl restart docker
	runsc --version
	docker info --format '{{.DefaultRuntime}} {{json .Runtimes}}'
	[ "$(docker info --format '{{.DefaultRuntime}}')" = runsc ] || { echo "Docker's default runtime is not runsc" >&2; exit 1; }
	# a container starts, and under gVisor: its kernel is gVisor's own (4.19.0-gvisor), not the host's. dmesg showed this until
	# release-20261123.1, where an unprivileged container may no longer read the kernel log.
	# not piped straight into a check: a container that does not start must fail this step
	started=$(docker run --rm alpine:3 uname -r)
	echo "container kernel: $started (host: $(uname -r))"
	case "$started" in
	*gvisor*) ;;
	*) echo "the container does not run under gVisor" >&2; exit 1 ;;
	esac
	;;
docker-sysbox)
	# sysbox from its published package: an OCI runtime, a fork of runc, that puts every container in a Linux user
	# namespace (and virtualizes procfs and sysfs). Rootful Docker only, on a host with systemd, which the runner is.
	case $(uname -m) in aarch64 | arm64) arch=arm64 ;; *) arch=amd64 ;; esac
	deb=sysbox-ce_${SYSBOX_VERSION}.linux_${arch}.deb
	case "$arch" in
	amd64) sum=$SYSBOX_SHA256_AMD64 ;;
	arm64) sum=$SYSBOX_SHA256_ARM64 ;;
	esac
	tmp=$(mktemp -d)
	(
		cd "$tmp"
		curl -fsSL -o "$deb" "https://github.com/nestybox/sysbox/releases/download/v${SYSBOX_VERSION}/${deb}"
		echo "$sum  $deb" | sha256sum -c
		# the package's postinst edits /etc/docker/daemon.json and its network settings with jq
		sudo apt-get install -y jq
		sudo apt-get install -y "./$deb"
	)
	rm -rf "$tmp"
	# makes it the engine's default: a template that names no runtime, and every container of egzo's own, runs under it,
	# so sysbox is what the host is (docs/sysbox.md)
	sudo jq '. + {"default-runtime": "sysbox-runc"}' /etc/docker/daemon.json | sudo tee /etc/docker/daemon.json.new
	sudo mv /etc/docker/daemon.json.new /etc/docker/daemon.json
	sudo systemctl restart docker
	sysbox-runc --version
	docker info --format '{{.DefaultRuntime}} {{json .Runtimes}}'
	# Ubuntu 25.04 and later ship an AppArmor profile for fusermount3 that denies the FUSE mounts sysbox-fs makes under
	# /var/lib/sysboxfs, so no sysbox container starts (sysbox#947, open; the profile's local file is where its author says
	# to allow it). The runner is Ubuntu 26.04.
	if [ -f /etc/apparmor.d/fusermount3 ] && command -v apparmor_parser >/dev/null 2>&1; then
		sudo mkdir -p /etc/apparmor.d/local
		cat <<-'RULES' | sudo tee /etc/apparmor.d/local/fusermount3 >/dev/null
		# allow Sysbox to create fuse mounts (docs/sysbox.md; sysbox#947)
		mount fstype=@{fuse_types} options=(nosuid,nodev,rw) -> /var/lib/sysboxfs/**/,
		mount fstype=@{fuse_types} options=(nosuid,nodev,ro) -> /var/lib/sysboxfs/**/,
		umount /var/lib/sysboxfs/**/,
		RULES
		sudo apparmor_parser -r /etc/apparmor.d/fusermount3
		sudo systemctl restart sysbox
	fi
	# a container starts under it, and is in a user namespace: the ids inside are mapped, not the host's
	if ! started=$(docker run --rm alpine:3 cat /proc/self/uid_map); then
		systemctl status --no-pager sysbox sysbox-fs sysbox-mgr 2>&1 || true
		journalctl -u sysbox-fs -u sysbox-mgr -n 60 --no-pager 2>&1 || true
		exit 1
	fi
	echo "$started"
	[ "$(echo "$started" | awk 'NR==1 {print $2}')" != "0" ]
	;;
docker-kata)
	# Kata gives each container a VM, so it needs KVM: the hosted amd64 runners have /dev/kvm. Without it no Kata container starts.
	if [ ! -e /dev/kvm ]; then
		echo "::error::docker-kata needs KVM, and this runner has no /dev/kvm" >&2
		exit 1
	fi
	sudo chmod 666 /dev/kvm
	ls -l /dev/kvm
	# The static release, checked against its published sum, without the parts for GPUs, confidential computing and debugging.
	# It unpacks under /opt/kata.
	start=$(date +%s)
	tmp=$(mktemp -d)
	curl -fsSL -o "$tmp/kata.tar.zst" \
		"https://github.com/kata-containers/kata-containers/releases/download/${KATA_VERSION}/kata-static-${KATA_VERSION}-amd64.tar.zst"
	echo "$KATA_SHA256_AMD64  $tmp/kata.tar.zst" | sha256sum -c
	sudo tar --zstd -xf "$tmp/kata.tar.zst" -C / --exclude='*nvidia*' --exclude='*debug*' --exclude='*openvmm*' --exclude='*coco*' \
		--exclude='*devkit*' --exclude='*mariner*' --exclude='*confidential*' --exclude='*tdx*' --exclude='*snp*'
	rm -rf "$tmp"
	# The Rust runtime with QEMU. A guest gets the agent's memory limit, or default_memory without one (2048 MB as shipped): 1 GB
	# is enough for the specs and leaves the runner room for the agents of a spec.
	config=/opt/kata/share/defaults/kata-containers/runtime-rs/configuration-qemu-runtime-rs.toml
	sudo sed -i 's/^default_memory = .*/default_memory = 1024/' "$config"
	grep -E '^(default_memory|default_vcpus|static_sandbox_resource_mgmt)' "$config"
	# registered as the runtime kata, besides runc, which stays the default: a template names it (runtime: kata), and on this
	# platform the specs give it to every template that names none (specs/conftest.py). A reload is enough for a new runtime.
	[ -f /etc/docker/daemon.json ] || echo '{}' | sudo tee /etc/docker/daemon.json >/dev/null
	sudo jq --arg config "$config" '.runtimes.kata = {"runtimeType": "/opt/kata/runtime-rs/bin/containerd-shim-kata-v2", "options": {"ConfigPath": $config}}' \
		/etc/docker/daemon.json | sudo tee /etc/docker/daemon.json.new
	sudo mv /etc/docker/daemon.json.new /etc/docker/daemon.json
	sudo systemctl reload docker
	echo "installed in $(($(date +%s) - start))s"
	docker info --format '{{.DefaultRuntime}} {{json .Runtimes}}' | head -c 400
	echo
	# a container starts under Kata: its kernel is the guest's, not the host's
	start=$(date +%s)
	if ! started=$(docker run --rm --runtime kata alpine:3 uname -r); then
		sudo journalctl -u docker -u containerd -n 80 --no-pager 2>&1 || true
		exit 1
	fi
	echo "container kernel: $started (host: $(uname -r)), first Kata container in $(($(date +%s) - start))s"
	[ "$started" != "$(uname -r)" ] || { echo "the container does not run under Kata" >&2; exit 1; }
	;;
podman)
	install_latest_podman
	insecure_test_registry
	# rootful Podman: the API service of root on /run/podman/podman.sock, which the runner user may use (the VM is thrown away).
	# systemd's podman.socket makes /run/podman readable by root only, so the service is started here instead.
	# Ubuntu's AppArmor puts a rootful Podman container's init and its exec'd processes in two stacked profiles as soon as
	# no-new-privileges is set, and they then cannot signal or inspect each other (docs/podman.md).
	sudo mkdir -p /etc/containers/containers.conf.d
	printf '[containers]\napparmor_profile = "unconfined"\n' | sudo tee /etc/containers/containers.conf.d/50-spec-apparmor.conf
	sudo systemctl disable --now podman.socket podman.service 2>/dev/null || true
	sudo rm -rf /run/podman
	sudo mkdir -m 0755 /run/podman
	sudo nohup podman system service --time=0 unix:///run/podman/podman.sock >/tmp/podman-service.log 2>&1 &
	for _ in $(seq 1 30); do [ -S /run/podman/podman.sock ] && break; sleep 1; done
	[ -S /run/podman/podman.sock ] || { cat /tmp/podman-service.log; echo "the Podman socket did not appear" >&2; exit 1; }
	sudo chmod 0666 /run/podman/podman.sock
	ls -ld /run/podman /run/podman/podman.sock
	sudo podman version
	sudo podman info || true
	;;
podman-rootless)
	install_latest_podman
	insecure_test_registry
	# rootless Podman: a user socket in $XDG_RUNTIME_DIR/podman/podman.sock, served by `podman system service`
	runtime=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
	sudo mkdir -p "$runtime"
	sudo chown "$(id -u):$(id -g)" "$runtime"
	chmod 0700 "$runtime"
	mkdir -p "$runtime/podman"
	nohup podman system service --time=0 "unix://$runtime/podman/podman.sock" >"$runtime/podman/service.log" 2>&1 &
	for _ in $(seq 1 30); do [ -S "$runtime/podman/podman.sock" ] && break; sleep 1; done
	[ -S "$runtime/podman/podman.sock" ] || { cat "$runtime/podman/service.log"; echo "the Podman user socket did not appear" >&2; exit 1; }
	[ -z "${GITHUB_ENV:-}" ] || echo "XDG_RUNTIME_DIR=$runtime" >>"$GITHUB_ENV"
	podman version
	podman info || true
	;;
*)
	echo "ci-engine.sh: unknown platform $platform" >&2
	exit 2
	;;
esac
