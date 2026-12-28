#!/usr/bin/env bash
# Turns this host into a K3s node. Safe to run again: every step checks the current state first and only
# changes what differs, and a failed run can simply be repeated.
#
#   server  a control-plane node with embedded etcd. Without --server it starts a new cluster (--cluster-init).
#           With --server and --token-file it joins an existing cluster as a server, using the server
#           node-token (not a bootstrap token). Either way it sits behind a stable API name.
#   agent   a worker that joins an existing cluster through that API name
#
# Everything that is downloaded (the K3s binary and K3s' install script) is verified against the SHA-256
# pinned in deploy/k3s/k3s.env before the host is touched. The join token is read from a file, never
# from a command line, and is never printed.
#
# Usage: scripts/k3s/bootstrap.sh --api-name NAME [--role server|agent] [--dry-run]
#          [--flannel-backend wireguard-native|vxlan] [--node-name NAME] [--node-ip IP] [--node-external-ip IP]
#          [--server URL --token-file FILE]   (required for agent and for a server that joins)
#          [--kubeconfig-out FILE]            (server only; writes an admin kubeconfig that uses the API name)
#          [--disable-apparmor]               (see below)
#          [--label KEY=VALUE]...             (node labels, e.g. moduverdan.io/zone=a; applied at registration)
#
# --disable-apparmor turns off containerd's default AppArmor profile for every container on this node. It
# exists for hosts where that profile breaks multi-process containers (Ubuntu 26.04 with AppArmor 5 and
# containerd 2.3 denies signals between a container's processes, so PostgreSQL cannot start). It weakens
# the node: seccomp, non-root, dropped capabilities, read-only file systems, Pod Security and network
# policies stay in place, the AppArmor layer does not. Use it only for test nodes, never silently.
set -Eeuo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source=../../deploy/k3s/k3s.env
. "$root/deploy/k3s/k3s.env"
# shellcheck source=output.sh
. "$root/scripts/k3s/output.sh"

role="server" api_name="" backend="wireguard-native" node_name="$(hostname)" node_ip="" node_external_ip=""
registry=""
labels=()
server_url="" token_file="" kubeconfig_out="" dry_run=0 disable_apparmor=0 restart_needed=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --role) role="${2:?--role needs a value}"; shift 2 ;;
    --api-name) api_name="${2:?--api-name needs a value}"; shift 2 ;;
    --flannel-backend) backend="${2:?--flannel-backend needs a value}"; shift 2 ;;
    --registry) registry="${2:?--registry needs a host}"; shift 2 ;;
    --node-name) node_name="${2:?--node-name needs a value}"; shift 2 ;;
    --node-ip) node_ip="${2:?--node-ip needs a value}"; shift 2 ;;
    --node-external-ip) node_external_ip="${2:?--node-external-ip needs a value}"; shift 2 ;;
    --label) labels+=("${2:?--label needs KEY=VALUE}"); shift 2 ;;
    --server) server_url="${2:?--server needs a URL}"; shift 2 ;;
    --token-file) token_file="${2:?--token-file needs a file}"; shift 2 ;;
    --kubeconfig-out) kubeconfig_out="${2:?--kubeconfig-out needs a file}"; shift 2 ;;
    --dry-run) dry_run=1; shift ;;
    --disable-apparmor) disable_apparmor=1; shift ;;
    *) ui_error "unknown option $1"; exit 2 ;;
  esac
done

die() { ui_die "$*"; }
step() { ui_sub "$*"; }
note() { ui_info "$*"; }
act() { if [[ "$dry_run" -eq 1 ]]; then note "would run: $*"; else "$@"; fi; }

[[ "$role" == server || "$role" == agent ]] || die "--role must be server or agent"
[[ -n "$api_name" ]] || die "--api-name is required: nodes must join through a stable name, never through one node's address"
[[ "$api_name" =~ ^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$ ]] || die "--api-name must be a DNS name or IP address"
[[ "$node_name" =~ ^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ ]] || die "--node-name must be a valid Kubernetes node name"
# Same rules as the node registry: DNS-style prefix that is not in the reserved kubernetes.io / k8s.io domains.
label_key_re='^(([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)*[a-z0-9]([a-z0-9-]*[a-z0-9])?/)?[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$'
label_value_re='^([A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?)?$'
for label in ${labels[@]+"${labels[@]}"}; do
  key="${label%%=*}"; value="${label#*=}"
  [[ "$label" == *=* && "$key" =~ $label_key_re && "$value" =~ $label_value_re ]] || die "--label must be KEY=VALUE with a valid key and value: $key"
  prefix="${key%/*}"
  [[ "$key" != */* || ( "$prefix" != kubernetes.io && "$prefix" != *.kubernetes.io && "$prefix" != k8s.io && "$prefix" != *.k8s.io ) ]] || die "label prefix $prefix is reserved"
done
# Labels are written into the K3s configuration; K3s applies them when the node registers.
node_label_lines() {
  (( ${#labels[@]} )) || return 0
  printf 'node-label:\n'
  printf '  - "%s"\n' "${labels[@]}"
}
# A joining node is an agent, or a server that was given --server (it joins instead of starting a cluster).
joining=0
if [[ "$role" == agent || -n "$server_url" ]]; then
  joining=1
  [[ -n "$server_url" && -n "$token_file" ]] || die "a $role that joins needs --server and --token-file"
  [[ "$server_url" == "https://$api_name:6443" ]] || die "--server must be https://$api_name:6443 (the stable API name)"
  [[ -r "$token_file" || "$dry_run" -eq 1 ]] || die "token file $token_file is not readable"
  # k3s resolves a relative token-file against its own working directory (/), not this script's.
  token_file="$(cd "$(dirname "$token_file")" && pwd)/$(basename "$token_file")"
fi
[[ "$dry_run" -eq 1 || "$(id -u)" -eq 0 ]] || die "run as root (or use --dry-run to see the plan)"

case "$(uname -m)" in
  x86_64) arch=amd64; binary_name=k3s; expected_sha="$K3S_SHA256_AMD64" ;;
  aarch64|arm64) arch=arm64; binary_name=k3s-arm64; expected_sha="$K3S_SHA256_ARM64" ;;
  *) die "unsupported architecture $(uname -m)" ;;
esac
release_base="${K3S_RELEASE_BASE:-https://github.com/k3s-io/k3s/releases/download}"
raw_base="${K3S_RAW_BASE:-https://raw.githubusercontent.com/k3s-io/k3s}"
version_path="${K3S_VERSION//+/%2B}"

step "preflight ($role)"
# A new cluster has no API yet, so an unreachable API is expected; a joining node needs it.
new_cluster_flag=""
[[ "$role" == server && -z "$server_url" ]] && new_cluster_flag="--new-cluster"
"$root/scripts/k3s/preflight.sh" --role "$role" --api-name "$api_name" --flannel-backend "$backend" ${registry:+--registry "$registry"} ${new_cluster_flag:+"$new_cluster_flag"} || die "preflight failed; nothing was changed"

step "host prerequisites"
if command -v curl >/dev/null 2>&1; then note "curl is installed"
elif [[ "$dry_run" -eq 1 ]]; then note "would install curl"
else
  DEBIAN_FRONTEND=noninteractive apt-get update -qq >/dev/null && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq curl >/dev/null || die "could not install curl"
  note "installed curl"
fi

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# Verification comes before any change to the host, so a tampered download leaves nothing behind.
fetch_verified() { # url sha256 destination
  curl -fsSL --retry 3 -o "$3" "$1" || die "download failed: $1"
  printf '%s  %s\n' "$2" "$3" | sha256sum -c --status || die "checksum mismatch for $1 (expected $2); nothing was installed"
}
current_sha=""
[[ -x /usr/local/bin/k3s ]] && current_sha="$(sha256sum /usr/local/bin/k3s | cut -d' ' -f1)"
step "K3s ${K3S_VERSION} binary and install script"
if [[ "$current_sha" == "$expected_sha" ]]; then
  note "binary already at ${K3S_VERSION} (checksum matches)"
  need_binary=0
else
  need_binary=1
  if [[ "$dry_run" -eq 1 ]]; then note "would download and verify $binary_name ${K3S_VERSION}"
  else fetch_verified "$release_base/$version_path/$binary_name" "$expected_sha" "$work/k3s"; note "downloaded and verified"; fi
fi
if [[ "$dry_run" -eq 1 ]]; then note "would download and verify install.sh for ${K3S_VERSION}"
else fetch_verified "$raw_base/$version_path/install.sh" "$K3S_INSTALL_SH_SHA256" "$work/install.sh"; fi

write_file() { # path mode content-file : writes only when the content differs
  if [[ -f "$1" ]] && cmp -s "$1" "$3"; then note "$1 unchanged"; return 0; fi
  act install -D -m "$2" "$3" "$1"; [[ "$dry_run" -eq 1 ]] || note "wrote $1"
}

step "host configuration"
container="$(systemd-detect-virt --container 2>/dev/null || true)"
printf 'net.ipv4.ip_forward = 1\nnet.bridge.bridge-nf-call-iptables = 1\nnet.bridge.bridge-nf-call-ip6tables = 1\nfs.inotify.max_user_instances = 512\nfs.inotify.max_user_watches = 524288\n' > "$work/sysctl.conf"
write_file /etc/sysctl.d/90-moduverdan.conf 0644 "$work/sysctl.conf"
if [[ -z "$container" || "$container" == none ]]; then
  printf 'overlay\nbr_netfilter\n%s' "$([[ "$backend" == wireguard-native ]] && echo wireguard)" > "$work/modules.conf"
  [[ "$backend" == wireguard-native ]] && printf '\n' >> "$work/modules.conf"
  write_file /etc/modules-load.d/moduverdan.conf 0644 "$work/modules.conf"
  if [[ "$dry_run" -eq 0 ]]; then modprobe overlay; modprobe br_netfilter; [[ "$backend" != wireguard-native ]] || modprobe wireguard; fi
else
  note "container ($container): kernel modules are managed by the host"
  if [[ ! -e /dev/kmsg ]]; then
    printf 'L /dev/kmsg - - - - /dev/console\n' > "$work/kmsg.conf"
    write_file /etc/tmpfiles.d/moduverdan-kmsg.conf 0644 "$work/kmsg.conf"
    [[ "$dry_run" -eq 1 ]] || systemd-tmpfiles --create /etc/tmpfiles.d/moduverdan-kmsg.conf
  fi
fi

# Applied after the modules are loaded, because the bridge keys only exist once br_netfilter is there.
# A container shares the host's kernel: some keys are read-only there, which is not an error.
if [[ "$dry_run" -eq 0 ]]; then
  sysctl -q -p /etc/sysctl.d/90-moduverdan.conf >/dev/null 2>&1 || note "some sysctl keys could not be set$([[ -n "$container" && "$container" != none ]] && echo ' (expected in a container)')"
fi

step "K3s installation"
if [[ "$need_binary" -eq 1 ]]; then act install -m 0755 "$work/k3s" /usr/local/bin/k3s; fi
if [[ "$dry_run" -eq 0 ]]; then
  INSTALL_K3S_SKIP_DOWNLOAD=true INSTALL_K3S_SKIP_START=true INSTALL_K3S_EXEC="$role" sh "$work/install.sh" >/dev/null
  note "systemd unit and helper scripts written"
else note "would run the verified install script (unit and helpers only; it does not download K3s)"; fi

step "K3s configuration"
if [[ "$role" == server && "$joining" -eq 0 ]]; then
  {
    printf 'cluster-init: true\nnode-name: %s\nwrite-kubeconfig-mode: "0600"\nsecrets-encryption: true\nflannel-backend: %s\n' "$node_name" "$backend"
    printf 'tls-san:\n  - %s\n' "$api_name"
    [[ -z "$node_ip" ]] || printf 'node-ip: %s\n' "$node_ip"
    [[ -z "$node_external_ip" ]] || printf 'node-external-ip: %s\n' "$node_external_ip"
    node_label_lines
  } > "$work/config.yaml"
elif [[ "$role" == server ]]; then
  # A joining server must match the cluster's encryption and network settings, so they are set explicitly.
  {
    printf 'server: %s\ntoken-file: %s\nnode-name: %s\nwrite-kubeconfig-mode: "0600"\nsecrets-encryption: true\nflannel-backend: %s\n' "$server_url" "$token_file" "$node_name" "$backend"
    printf 'tls-san:\n  - %s\n' "$api_name"
    [[ -z "$node_ip" ]] || printf 'node-ip: %s\n' "$node_ip"
    [[ -z "$node_external_ip" ]] || printf 'node-external-ip: %s\n' "$node_external_ip"
    node_label_lines
  } > "$work/config.yaml"
else
  {
    printf 'server: %s\ntoken-file: %s\nnode-name: %s\n' "$server_url" "$token_file" "$node_name"
    [[ -z "$node_ip" ]] || printf 'node-ip: %s\n' "$node_ip"
    [[ -z "$node_external_ip" ]] || printf 'node-external-ip: %s\n' "$node_external_ip"
    node_label_lines
  } > "$work/config.yaml"
fi
if [[ -f /etc/rancher/k3s/config.yaml ]] && ! cmp -s /etc/rancher/k3s/config.yaml "$work/config.yaml"; then
  diff -u /etc/rancher/k3s/config.yaml "$work/config.yaml" >&2 || true
  die "/etc/rancher/k3s/config.yaml differs from the requested configuration; review it and remove or adjust it, this script does not overwrite it"
fi
write_file /etc/rancher/k3s/config.yaml 0600 "$work/config.yaml"

dropin=/var/lib/rancher/k3s/agent/etc/containerd/config-v3.toml.d/10-moduverdan-no-apparmor.toml
if [[ "$disable_apparmor" -eq 1 ]]; then
  step "AppArmor for containers (switched off on request)"
  note "WARNING: containers on this node run without the AppArmor profile. Use this only on test nodes where the default profile breaks workloads."
  printf "[plugins.'io.containerd.cri.v1.runtime']\n  disable_apparmor = true\n" > "$work/apparmor.toml"
  if [[ ! -f "$dropin" ]] || ! cmp -s "$dropin" "$work/apparmor.toml"; then restart_needed=1; fi
  write_file "$dropin" 0644 "$work/apparmor.toml"
elif [[ -f "$dropin" ]]; then
  note "the AppArmor drop-in $dropin exists but --disable-apparmor was not given; remove the file and restart K3s to re-enable AppArmor"
fi

service=k3s; [[ "$role" == agent ]] && service=k3s-agent
step "start $service"
act systemctl daemon-reload
act systemctl enable --now "$service"
# containerd reads its configuration only at start, so a changed drop-in needs a restart of a running node.
if [[ "$restart_needed" -eq 1 ]] && { [[ "$dry_run" -eq 1 ]] || systemctl is-active --quiet "$service"; }; then
  act systemctl restart "$service"
fi

step "verification"
if [[ "$dry_run" -eq 1 ]]; then
  note "would wait for node $node_name to become Ready, for CoreDNS and Traefik, and check https://$api_name:6443/livez"
  exit 0
fi
if [[ "$role" == server ]]; then
  kubectl=(k3s kubectl)
  for _ in $(seq 1 90); do "${kubectl[@]}" get node "$node_name" >/dev/null 2>&1 && break; sleep 2; done
  "${kubectl[@]}" wait --for=condition=Ready "node/$node_name" --timeout=300s >/dev/null || die "node $node_name did not become Ready"
  note "node $node_name is Ready"
  for deployment in coredns traefik; do
    for _ in $(seq 1 90); do "${kubectl[@]}" -n kube-system get "deployment/$deployment" >/dev/null 2>&1 && break; sleep 2; done
    "${kubectl[@]}" -n kube-system rollout status "deployment/$deployment" --timeout=300s >/dev/null || die "$deployment did not become available"
    note "$deployment is available"
  done
  [[ "$("${kubectl[@]}" get node "$node_name" -o jsonpath='{.metadata.labels.node-role\.kubernetes\.io/etcd}')" == true ]] || die "the node does not run embedded etcd"
  note "embedded etcd is running"
  k3s secrets-encrypt status 2>/dev/null | grep -q 'Encryption Status: Enabled' && note "secrets are encrypted at rest" || die "secrets encryption is not enabled"
  # Through the stable name, authenticated and verified against the cluster CA: this also proves that
  # the API certificate is valid for that name (--tls-san). The API does not answer anonymous requests.
  "${kubectl[@]}" --server "https://$api_name:6443" get --raw=/livez >/dev/null 2>&1 \
    && note "API answers on https://$api_name:6443 with a certificate valid for that name" \
    || die "the API does not answer on https://$api_name:6443 with a valid certificate"
  if [[ -n "$kubeconfig_out" ]]; then
    umask 077
    install -d -m 700 "$(dirname "$kubeconfig_out")"
    sed "s#https://127.0.0.1:6443#https://$api_name:6443#" /etc/rancher/k3s/k3s.yaml > "$kubeconfig_out"
    note "wrote an admin kubeconfig to $kubeconfig_out (keep it private; deployments should use a target-scoped credential)"
  fi
  note "to add nodes: run scripts/k3s/bootstrap.sh --role agent --server https://$api_name:6443 --token-file FILE (the token is /var/lib/rancher/k3s/server/node-token; it is not printed here)"
  note "to add servers: run scripts/k3s/bootstrap.sh --role server --server https://$api_name:6443 --token-file FILE with the server node-token"
else
  for _ in $(seq 1 60); do systemctl is-active --quiet "$service" && break; sleep 2; done
  systemctl is-active --quiet "$service" || die "$service is not running"
  note "$service is running; check 'kubectl get nodes' on a server for $node_name"
fi
ui_ok "host bootstrap done"
