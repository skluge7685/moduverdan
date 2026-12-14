#!/usr/bin/env bash
# Read-only checks of a host before it becomes a K3s node. Nothing is changed. Every check is printed as
# pass, warn or fail; any fail ends with exit status 1, so a script or the node manager can gate on it.
#
# Usage: scripts/k3s/preflight.sh [--role server|agent] [--api-name NAME] [--flannel-backend BACKEND]
#   --role             server (control plane + etcd, default) or agent (workloads only)
#   --api-name         the stable name of the cluster API (DNS name or VIP); must resolve
#   --flannel-backend  wireguard-native (default, needed for external nodes) or vxlan
set -uo pipefail

role="server" api_name="" backend="wireguard-native"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --role) role="${2:?--role needs a value}"; shift 2 ;;
    --api-name) api_name="${2:?--api-name needs a value}"; shift 2 ;;
    --flannel-backend) backend="${2:?--flannel-backend needs a value}"; shift 2 ;;
    *) printf 'usage: %s [--role server|agent] [--api-name NAME] [--flannel-backend BACKEND]\n' "$0" >&2; exit 2 ;;
  esac
done
[[ "$role" == server || "$role" == agent ]] || { printf 'preflight: --role must be server or agent\n' >&2; exit 2; }

failures=0 warnings=0
report() { # status id detail
  printf '%-5s %-18s %s\n' "$1" "$2" "$3"
  case "$1" in fail) failures=$((failures + 1)) ;; warn) warnings=$((warnings + 1)) ;; esac
}

# Operating system and architecture
. /etc/os-release 2>/dev/null || true
case "${ID:-}-${VERSION_ID:-}" in
  ubuntu-22.04|ubuntu-24.04|ubuntu-26.04|debian-12) report pass os "${PRETTY_NAME:-$ID $VERSION_ID}" ;;
  *) report fail os "${PRETTY_NAME:-unknown} is not supported (Ubuntu 22.04/24.04/26.04 or Debian 12)" ;;
esac
case "$(uname -m)" in
  x86_64|aarch64) report pass architecture "$(uname -m)" ;;
  *) report fail architecture "$(uname -m) is not supported (amd64 or arm64)" ;;
esac

# Privileges: reading is enough here, installing needs root.
if [[ "$(id -u)" -eq 0 ]] || sudo -n true 2>/dev/null; then report pass privileges "root or passwordless sudo"
else report warn privileges "not root and no passwordless sudo; the bootstrap needs root"; fi

# Resources
cpus="$(nproc)"
min_cpu=1; [[ "$role" == server ]] && min_cpu=2
if (( cpus >= min_cpu )); then report pass cpu "$cpus CPU(s)"; else report fail cpu "$cpus CPU(s), a $role needs at least $min_cpu"; fi
memory_mb="$(awk '/MemTotal/ {print int($2/1024)}' /proc/meminfo)"
min_mem=512; [[ "$role" == server ]] && min_mem=1900
if (( memory_mb >= min_mem )); then report pass memory "${memory_mb} MiB"; else report fail memory "${memory_mb} MiB, a $role needs at least ${min_mem} MiB"; fi
state_dir=/var/lib; [[ -d /var/lib/rancher ]] && state_dir=/var/lib/rancher
free_gb="$(df -BG --output=avail "$state_dir" | tail -1 | tr -dc '0-9')"
if (( free_gb >= 20 )); then report pass disk "${free_gb} GiB free under $state_dir"
elif (( free_gb >= 10 )); then report warn disk "${free_gb} GiB free under $state_dir; 20 GiB or more is recommended"
else report fail disk "${free_gb} GiB free under $state_dir; at least 10 GiB is required"; fi

# Kernel and cgroups
container="$(systemd-detect-virt --container 2>/dev/null || true)"
if [[ -n "$container" && "$container" != none ]]; then
  report warn virtualization "running in a $container container: the host owns the kernel modules and network buffers. K3s needs nesting, an unconfined profile and /dev/kmsg (the bootstrap provides it), and network policies may not be enforced completely: verify with scripts/k8s-smoke.sh"
else
  report pass virtualization "virtual machine or bare metal"
fi
if [[ "$(stat -fc %T /sys/fs/cgroup 2>/dev/null)" == cgroup2fs ]]; then report pass cgroups "cgroup v2"
else report fail cgroups "cgroup v2 is required"; fi
# Swap counts against nothing in Kubernetes accounting; K3s runs with it, but memory limits are then less reliable.
if [[ -z "$(swapon --noheadings 2>/dev/null)" ]]; then report pass swap "off"
else report warn swap "swap is on; K3s tolerates it, but memory limits are less reliable (run 'swapoff -a' and clean /etc/fstab, or ask the host to remove it)"; fi
# Check what the running kernel provides, not module files: a container sees the host's kernel only.
if grep -qw overlay /proc/filesystems || modinfo overlay >/dev/null 2>&1; then report pass kernel-overlay "overlay file system available (the bootstrap loads the module if needed)"
else report fail kernel-overlay "the overlay file system is not available"; fi
if [[ -e /proc/sys/net/bridge/bridge-nf-call-iptables ]] || grep -qw br_netfilter /proc/modules || modinfo br_netfilter >/dev/null 2>&1; then
  report pass kernel-br_netfilter "bridged traffic is visible to iptables"
else report fail kernel-br_netfilter "br_netfilter is not available"; fi
if [[ -e /dev/kmsg ]]; then report pass dev-kmsg "present"
elif [[ -n "$container" && "$container" != none ]]; then report warn dev-kmsg "missing in this container; the bootstrap links /dev/kmsg to /dev/console"
else report fail dev-kmsg "missing"; fi
if [[ "$backend" == wireguard-native ]]; then
  if [[ -d /sys/module/wireguard ]] || grep -qw wireguard /proc/modules || modinfo wireguard >/dev/null 2>&1; then report pass kernel-wireguard "available"
  elif [[ -n "$container" && "$container" != none ]]; then report warn kernel-wireguard "cannot be verified from inside a container; ask the host, or use --flannel-backend vxlan for a node without external peers"
  else report fail kernel-wireguard "needed for flannel wireguard-native (external nodes); install wireguard or use --flannel-backend vxlan"; fi
fi

# Time: certificates and etcd depend on a correct clock.
if [[ "$(timedatectl show -p NTPSynchronized --value 2>/dev/null)" == yes ]]; then report pass time-sync "clock is synchronised"
else report fail time-sync "the clock is not synchronised (enable systemd-timesyncd or chrony)"; fi

# Identity: cloned VMs share a hostname or machine-id, which breaks node registration.
host="$(hostname)"
if [[ "$host" =~ ^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ && "$host" != localhost ]]; then report pass hostname "$host"
else report fail hostname "\"$host\" is not a valid, unique node name (lowercase letters, digits, dashes; not localhost)"; fi
if [[ -s /etc/machine-id ]]; then report pass machine-id "present"; else report fail machine-id "missing; a cloned VM needs a fresh one"; fi

# Ports that K3s, Traefik and WireGuard need. On a node where K3s already runs, its own listeners are fine,
# so running the bootstrap again does not fail on itself.
listening() { ss -H -ltn 2>/dev/null | awk '{print $4}' | grep -Eq "[:.]$1\$"; }
owned_by_k3s() { ss -H -ltnp "sport = :$1" 2>/dev/null | grep -q '"k3s'; }
port_check() { # port label
  if ! listening "$1"; then report pass "port-$1" "free"
  elif owned_by_k3s "$1"; then report pass "port-$1" "in use by the running K3s"
  else report fail "port-$1" "already in use${2:+ ($2)}"; fi
}
for port in 6443 10250 80 443; do port_check "$port"; done
if [[ "$role" == server ]]; then
  for port in 2379 2380; do port_check "$port" etcd; done
fi

# Leftovers and neighbours
if [[ -e /etc/rancher/k3s || -x /usr/local/bin/k3s ]]; then report warn existing-k3s "K3s is already installed; the bootstrap will check it instead of installing"; else report pass existing-k3s "none"; fi
if systemctl is-active --quiet docker 2>/dev/null; then report warn docker "Docker is running; it can stay, but its published ports must not use 80/443/6443"; fi

# Reachability
if [[ -n "$api_name" ]]; then
  if getent ahosts "$api_name" >/dev/null 2>&1; then report pass api-name "$api_name resolves to $(getent ahosts "$api_name" | awk 'NR==1 {print $1}')"
  else report fail api-name "$api_name does not resolve; set up the DNS name or VIP first"; fi
else
  report warn api-name "no --api-name given; the API name must be stable before more nodes can join"
fi
for url in https://github.com https://update.k3s.io/v1-release/channels; do
  if curl -fsS -o /dev/null --max-time 10 "$url" 2>/dev/null; then report pass "reach-$(printf '%s' "${url#https://}" | cut -d/ -f1)" "reachable"
  else report fail "reach-$(printf '%s' "${url#https://}" | cut -d/ -f1)" "$url is not reachable"; fi
done

printf '\n%s failure(s), %s warning(s)\n' "$failures" "$warnings"
[[ "$failures" -eq 0 ]]
