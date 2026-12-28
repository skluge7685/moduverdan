#!/usr/bin/env bash
# Installs helm, kubectl and k3d at pinned versions after verifying pinned SHA-256 checksums. Used on
# Node 1 and in CI so both run the same tools. Needs no root: binaries go to ~/.local/bin (or --bin-dir).
#
# Usage: scripts/install-k8s-tools.sh [--bin-dir DIR]
set -Eeuo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=k3s/output.sh
. "$root/scripts/k3s/output.sh"

HELM_VERSION="v4.3.3"
KUBECTL_VERSION="v1.37.4"
K3D_VERSION="v5.9.0"

bin_dir="${HOME}/.local/bin"
if [[ "${1:-}" == "--bin-dir" ]]; then bin_dir="${2:?--bin-dir needs a directory}"; fi

case "$(uname -m)" in
  x86_64) arch=amd64
    helm_sha="6cdf79e68da335e67f615c89c9ff090ff4733dbfef5ee8fd5f93ffbdd7460656"
    kubectl_sha="dbb78632a3ce9f64c5dbe98bf4200d3063ef67f806745cdf95caf0e1497f4ca8"
    k3d_sha="06d8f25bc3a971c4eb29e0ff08429b180402db0f4dec838c9eac427e296800a0" ;;
  aarch64|arm64) arch=arm64
    helm_sha="4df87b2eb63600185b960efb3eb16524e4cc50a0165555943639fae4ca462637"
    kubectl_sha="266da77a984d697e61062c7e37ddfee81b95804913ea7e564a9188a04784d871"
    k3d_sha="03cde5cf23e6e8e67de5a039ecf26e5b85aca82fba3e5d13dadf904cd218a250" ;;
  *) ui_die "unsupported architecture $(uname -m)" ;;
esac

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir -p "$bin_dir"

fetch() { # url sha256 file
  curl -fsSL --retry 3 -o "$work/$3" "$1"
  printf '%s  %s\n' "$2" "$work/$3" | sha256sum -c --status || ui_die "checksum mismatch for $1"
}

fetch "https://get.helm.sh/helm-${HELM_VERSION}-linux-${arch}.tar.gz" "$helm_sha" helm.tgz
tar -xzf "$work/helm.tgz" -C "$work" "linux-${arch}/helm"
install -m 0755 "$work/linux-${arch}/helm" "$bin_dir/helm"

fetch "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/${arch}/kubectl" "$kubectl_sha" kubectl
install -m 0755 "$work/kubectl" "$bin_dir/kubectl"

fetch "https://github.com/k3d-io/k3d/releases/download/${K3D_VERSION}/k3d-linux-${arch}" "$k3d_sha" k3d
install -m 0755 "$work/k3d" "$bin_dir/k3d"

ui_ok "installed helm $HELM_VERSION, kubectl $KUBECTL_VERSION, k3d $K3D_VERSION in $bin_dir"
case ":$PATH:" in *":$bin_dir:"*) ;; *) ui_info "add $bin_dir to your PATH" ;; esac
