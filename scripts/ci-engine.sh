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

# EXPERIMENT (not for main): replace the runner's Podman 5.7.0 with the newest upstream Podman and netavark, from the static build
# of https://github.com/mgoltzsche/podman-static (podman 6.2.1, netavark 2.1.0, aardvark-dns 2.1.0, conmon 2.2.1, pasta, crun 1.31).
# Only the binaries are installed, into /usr/local, which comes first in PATH (sudo's secure_path too) and in Podman's helper
# directories; the distribution's /etc/containers is kept, so only the versions change. Its runc is left out: Docker, which the
# specs' test registry runs on, would pick it up from PATH.
PODMAN_STATIC_VERSION=v6.2.1
PODMAN_STATIC_SHA256_AMD64=e95435d3ad37be41ec00a6b10ea5063563c9f8b485da47fbb1cbc21eb102464f
install_latest_podman() {
	echo "before: $(command -v podman) $(podman --version)"
	dir=$(mktemp -d)
	curl -fsSL -o "$dir/podman.tar.gz" "https://github.com/mgoltzsche/podman-static/releases/download/$PODMAN_STATIC_VERSION/podman-linux-amd64.tar.gz"
	echo "$PODMAN_STATIC_SHA256_AMD64  $dir/podman.tar.gz" | sha256sum -c -
	tar -xzf "$dir/podman.tar.gz" -C "$dir"
	rm -f "$dir/podman-linux-amd64/usr/local/bin/runc"
	sudo cp -r "$dir/podman-linux-amd64/usr/." /usr/
	# Two settings of Ubuntu's Podman 5.7 configuration that the new versions refuse:
	# - netavark 2.0 removed its iptables backend, and Ubuntu's containers.conf selects it: use nftables.
	# - The storage library of Podman 6 applies storage.conf's graphroot and runroot to rootless users too (rootless_storage_path
	#   is deprecated), and Ubuntu's sets the rootful /var/lib/containers/storage: use upstream's storage.conf, which sets neither,
	#   as a distribution shipping Podman 6 would.
	echo "Ubuntu's firewall setting:"; grep -rn firewall_driver /etc/containers/containers.conf /usr/share/containers/containers.conf 2>/dev/null | grep -v '^\s*#' || true
	sudo mkdir -p /etc/containers/containers.conf.d
	printf '[network]\nfirewall_driver = "nftables"\n' | sudo tee /etc/containers/containers.conf.d/40-spec-nftables.conf
	if [ -f /etc/containers/storage.conf ]; then sudo mv /etc/containers/storage.conf /etc/containers/storage.conf.ubuntu; fi
	sudo cp "$dir/podman-linux-amd64/etc/containers/storage.conf" /etc/containers/storage.conf
	rm -rf "$dir"
	hash -r 2>/dev/null || true
	echo "after: $(command -v podman) $(podman --version); sudo: $(sudo sh -c 'command -v podman')"
	/usr/local/lib/podman/netavark --version
	/usr/local/lib/podman/aardvark-dns --version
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
