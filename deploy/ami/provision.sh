#!/bin/bash
set -euo pipefail

export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y --no-install-recommends \
  podman uidmap slirp4netns fuse-overlayfs crun conmon netavark \
  nfs-common amazon-efs-utils stunnel4 jq curl ca-certificates awscli

# Fixed UID/GID so the EFS access point POSIX identity is stable.
if ! getent group 1500 >/dev/null 2>&1; then
  groupadd --gid 1500 vst
fi
if ! id vst >/dev/null 2>&1; then
  useradd --create-home --uid 1500 --gid 1500 --shell /bin/bash vst
fi
usermod --add-subuids 100000-165535 --add-subgids 100000-165535 vst
loginctl enable-linger vst

install -d -o vst -g vst /var/lib/vst-worker /mnt/vst-plugins
install -m 0755 /tmp/vst-install/engine /usr/local/bin/engine
install -m 0755 /tmp/vst-install/worker /usr/local/bin/worker
install -m 0644 /tmp/vst-install/vst-worker.service /etc/systemd/system/vst-worker.service
install -m 0644 /tmp/vst-install/vst-worker.env.example /etc/vst-worker.env.example
touch /etc/vst-worker.env
chmod 0600 /etc/vst-worker.env

# Ubuntu 24.04 restricts unprivileged user namespaces by default.
if [ -e /proc/sys/kernel/apparmor_restrict_unprivileged_userns ]; then
  echo "kernel.apparmor_restrict_unprivileged_userns=0" >/etc/sysctl.d/99-vst-worker.conf
  sysctl --system
fi

# Host image is tiny and always required. Runtime images are optional inputs.
sudo -u vst podman load -i /tmp/vst-install/host-image.tar
for image in /tmp/vst-install/runtime/*.tar; do
  [ -e "$image" ] || continue
  sudo -u vst podman load -i "$image"
done

systemctl daemon-reload
systemctl enable vst-worker.service
