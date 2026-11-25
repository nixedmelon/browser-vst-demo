#!/bin/bash
set -euo pipefail

export DEBIAN_FRONTEND=noninteractive

# EC2 instances get more consistent package lists from the regional mirror.
if [ -f /tmp/vst-install/build.env ]; then
  # shellcheck disable=SC1091
  . /tmp/vst-install/build.env
fi
if [ -n "${AWS_REGION:-}" ] && [ -f /etc/apt/sources.list ]; then
  sed -i "s|http://archive.ubuntu.com/ubuntu|http://${AWS_REGION}.ec2.archive.ubuntu.com/ubuntu|g" /etc/apt/sources.list
fi
apt-get update
apt-get install -y --no-install-recommends \
  podman uidmap slirp4netns fuse-overlayfs crun conmon catatonit \
  nfs-common jq curl ca-certificates awscli

# Wine plugin containers run with --init, and Podman looks for catatonit at
# this path rather than the location the Debian package installs it.
install -d /usr/libexec/podman
ln -sf /usr/bin/catatonit /usr/libexec/podman/catatonit

# Fixed UID/GID so the EFS access point POSIX identity is stable.
if ! getent group 1500 >/dev/null 2>&1; then
  groupadd --gid 1500 vst
fi
if ! id vst >/dev/null 2>&1; then
  useradd --create-home --uid 1500 --gid 1500 --shell /bin/bash vst
fi
usermod --add-subuids 100000-165535 --add-subgids 100000-165535 vst
loginctl enable-linger vst

install -d -m 0700 -o vst -g vst /run/user/1500
install -d -o vst -g vst /home/vst/.config/containers
cat >/home/vst/.config/containers/storage.conf <<CONF
[storage]
driver = "overlay"
runroot = "/run/user/1500/containers"
graphroot = "/home/vst/.local/share/containers/storage"

[storage.options]
mount_program = "/usr/bin/fuse-overlayfs"
CONF
# The user manager exposes only the memory and pids controllers, so rootless
# Podman cannot honor the catalog's CPU limits through systemd there. Use the
# service's delegated subtree with the cgroupfs manager instead.
cat >/home/vst/.config/containers/containers.conf <<CONF
[engine]
cgroup_manager = "cgroupfs"
CONF
chown -R vst:vst /home/vst/.config

install -d -o vst -g vst /var/lib/vst-worker /mnt/vst/plugins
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

# Runtime images are optional inputs.
load_image() {
  sudo -u vst -H env HOME=/home/vst XDG_RUNTIME_DIR=/run/user/1500 \
    sh -c 'cd "$HOME" && exec podman load -i "$1"' sh "$1"
}

for image in /tmp/vst-install/runtime/*.tar; do
  [ -e "$image" ] || continue
  load_image "$image"
done

# Preload the plugin collections from EFS so the first click on a worker does
# not pay the artifact verify + podman load cost. The build instance is given
# the worker security group, which the EFS mount target accepts for NFS.
if [ -f /tmp/vst-install/build.env ]; then
  # shellcheck disable=SC1091
  . /tmp/vst-install/build.env
fi
if [ -n "${EFS_ID:-}" ] && [ -n "${AWS_REGION:-}" ]; then
  install -d /mnt/vst/plugins
  mount -t nfs4 -o nfsvers=4.1,ro "${EFS_ID}.efs.${AWS_REGION}.amazonaws.com:/" /mnt/vst/plugins
  for image in /mnt/vst/plugins/*/image.tar; do
    [ -e "$image" ] || continue
    load_image "$image"
  done
  umount /mnt/vst/plugins
fi

systemctl daemon-reload
systemctl enable vst-worker.service
