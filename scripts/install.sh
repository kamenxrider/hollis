#!/bin/bash
# Install the published Apple Silicon bundle. Makes no model calls.
set -euo pipefail
umask 077
version=0.7.1
protocol=4
# Set pins together via authenticated refresh_lock.py after runtime publication.
# A placeholder source digest deliberately makes provenance verification fail closed.
source_commit=49bd38fa1cd0dc576d0a7df3f6b0093095761c91
# Pin the final release bundle SHA-256 before distributing this installer.
asset_sha256=14de97653cbed6a6fc44791e136bfcdadd31c2bc360bd999dcfbb263332dd989
repository=kamenxrider/hollis
bin_dir="${HOME}/.local/bin"
runtime_root="${HOME}/.local/share/hollis"
runtime_dir="$runtime_root/$version"
usage() {
  echo 'Usage: bash install.sh [--bin-dir /absolute/directory] [--runtime-only | --all-bridges | --import ROUTE ...]' >&2
  echo 'Repeat --import for each route. Default: install the runtime without opening Shortcuts.' >&2
  exit 2
}
mode=
routes=()
while [[ $# -gt 0 ]]; do
  case $1 in
    --bin-dir)
      [[ $# -ge 2 ]] || usage
      bin_dir=$2
      shift 2 ;;
    --runtime-only|--all-bridges)
      [[ -z $mode ]] || usage
      mode=$1
      shift ;;
    --import)
      [[ $# -ge 2 && ( -z $mode || $mode == --import ) ]] || usage
      case $2 in
        cloud|cloud-json|cloud-pro|cloud-pro-json|on-device|on-device-json|chatgpt|chatgpt-json|image) ;;
        *) usage ;;
      esac
      mode=--import
      routes+=("$2")
      shift 2 ;;
    *) usage ;;
  esac
done
[[ $bin_dir == /* ]] || { echo 'Choose an absolute installation directory.' >&2; exit 2; }
[[ $(uname -s) == Darwin && $(uname -m) == arm64 ]] || { echo 'Hollis inference requires an Apple silicon Mac.' >&2; exit 1; }
os_version=$(sw_vers -productVersion)
[[ ${os_version%%.*} -ge 27 ]] || { echo 'This bundle requires macOS 27 or later.' >&2; exit 1; }
for command in shasum unzip codesign install; do
  command -v "$command" >/dev/null || { echo "Required command missing: $command" >&2; exit 1; }
done
stage=$(mktemp -d "${TMPDIR:-/tmp}/hollis-install.XXXXXX")
runtime_stage=
cleanup() {
  rm -rf "$stage"
  if [[ -n $runtime_stage ]]; then
    rm -f "$runtime_stage/hollis" "$runtime_stage/hollis-native" \
      "$runtime_stage/manifest.json" "$runtime_stage/hollis-bridges.zip" "$runtime_stage/LICENSE"
    rmdir "$runtime_stage"
  fi
}
trap cleanup EXIT
asset="hollis-$version-darwin-arm64.zip"
if command -v gh >/dev/null; then
  gh release download "v$version" --repo "$repository" --dir "$stage" \
    --pattern "$asset" --pattern SHA256SUMS
else
  [[ $asset_sha256 =~ ^[0-9a-f]{64}$ ]] || { echo 'Installer release SHA-256 is not pinned; use a published installer with asset_sha256 set, or install gh for build-provenance verification.' >&2; exit 1; }
  command -v curl >/dev/null || { echo 'Required command missing: curl' >&2; exit 1; }
  release_url="https://github.com/$repository/releases/download/v$version"
  curl -fsSL "$release_url/$asset" -o "$stage/$asset"
  curl -fsSL "$release_url/SHA256SUMS" -o "$stage/SHA256SUMS"
  printf '%s  %s\n' "$asset_sha256" "$asset" > "$stage/PINNED_SHA256SUMS"
  (cd "$stage" && shasum -a 256 -c PINNED_SHA256SUMS)
fi
(
  cd "$stage"
  awk -v asset="$asset" '$2 == asset { n++; print } END { if (n != 1) exit 1 }' \
    SHA256SUMS > SELECTED_SHA256SUMS
  shasum -a 256 -c SELECTED_SHA256SUMS
)
if command -v gh >/dev/null; then
  gh attestation verify "$stage/$asset" --repo "$repository" \
    --signer-workflow "$repository/.github/workflows/release.yml" \
    --source-ref "refs/tags/v$version" --source-digest "$source_commit" \
    --deny-self-hosted-runners
else
  printf "%s\n" "GitHub CLI not found: verified the download's SHA-256 checksum; install gh for build-provenance verification too."
fi
# Extract only after checksum verification (and provenance when gh is present).
unzip -q "$stage/$asset" -d "$stage/runtime"
codesign --verify --strict "$stage/runtime/hollis-native"
[[ $("$stage/runtime/hollis" --version) == "hollis $version" ]] || { echo "Runtime version mismatch." >&2; exit 1; }
[[ $("$stage/runtime/hollis-native" --version) == "hollis-native $version" ]] || { echo "Native helper version mismatch." >&2; exit 1; }
[[ $("$stage/runtime/hollis-native" --protocol-version) == "$protocol" ]] || { echo "Native helper protocol mismatch." >&2; exit 1; }
# Keep the full bundle beside the real executable, as Homebrew does.
for directory in "$HOME/.local" "$HOME/.local/share" "$runtime_root" "$runtime_dir" "$bin_dir"; do
  [[ ! -L $directory && ( ! -e $directory || -d $directory ) ]] || { echo 'Unsafe installation directory.' >&2; exit 1; }
done
for name in hollis hollis-native manifest.json hollis-bridges.zip LICENSE; do
  [[ -f $stage/runtime/$name && ! -L $stage/runtime/$name ]] || { echo "Missing regular bundle file: $name" >&2; exit 1; }
done
mkdir -p "$bin_dir" "$runtime_root"
# Compare physical directories so an alias such as version/. cannot turn
# the current executables into self-links or overwrite a rollback bundle.
for installed in "$runtime_root"/*; do
  if [[ -d $installed && ${installed##*/} =~ ^[0-9]+\.[0-9]+\.[0-9]+$ && $bin_dir -ef $installed ]]; then
    echo 'Choose a --bin-dir outside the installed runtime directory.' >&2
    exit 1
  fi
done
# Replace older plain files or our own links, never an unrelated symlink.
for name in hollis hollis-native; do
  destination="$bin_dir/$name"
  if [[ -L $destination ]]; then
    target=$(readlink "$destination")
    relative=${target#"$runtime_root/"}
    old_version=${relative%"/$name"}
    [[ $target == "$runtime_root/$old_version/$name" && $old_version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ && -f $destination ]] || { echo "Unsafe destination: $name" >&2; exit 1; }
  else
    [[ ! -e $destination || -f $destination ]] || { echo "Unsafe destination: $name" >&2; exit 1; }
  fi
done
if [[ -d $runtime_dir ]]; then
  # Reinstalling identical bytes is safe. Never mutate a running version.
  for name in hollis hollis-native manifest.json hollis-bridges.zip LICENSE; do
    [[ -f $runtime_dir/$name && ! -L $runtime_dir/$name ]] &&
      cmp -s "$stage/runtime/$name" "$runtime_dir/$name" || { echo "Existing bundle differs: $runtime_dir; move it aside before reinstalling." >&2; exit 1; }
  done
  [[ -x $runtime_dir/hollis && -x $runtime_dir/hollis-native ]] || { echo 'Existing bundle is not executable.' >&2; exit 1; }
else
  runtime_stage=$(mktemp -d "$runtime_root/.install.XXXXXX")
  install -m 755 "$stage/runtime/hollis" "$stage/runtime/hollis-native" "$runtime_stage/"
  install -m 644 "$stage/runtime/manifest.json" "$stage/runtime/hollis-bridges.zip" "$stage/runtime/LICENSE" "$runtime_stage/"
  mv "$runtime_stage" "$runtime_dir"
  runtime_stage=
fi
for name in hollis hollis-native; do
  ln -s "$runtime_dir/$name" "$stage/link-$name"
  mv -f "$stage/link-$name" "$bin_dir/$name"
done
printf '\nHollis %s installed in %s.\n' "$version" "$bin_dir"
# Keep archive validation, discovery, signing and duplicate prevention in one
# place. Only an explicit import option authorizes opening Add windows.
if [[ $mode == --all-bridges || $mode == --import ]]; then
  set -- setup --import --yes
  if [[ $mode == --import ]]; then set -- "$@" "${routes[@]}"; fi
  if ! "$bin_dir/hollis" "$@"; then
    echo 'The runtime is installed. Shortcut setup did not finish. Check hollis doctor before opening more imports.' >&2
    exit 1
  fi
else
  echo 'Local needs no Shortcut. To add bridges later, run hollis setup --import with the routes you want.'
fi
case ":$PATH:" in
  *":$bin_dir:"*) ;;
  *) printf 'Add this directory to your shell PATH: %s\n' "$bin_dir" ;;
esac
case ${SHELL##*/} in
  bash | zsh | fish) completion_help="hollis completion ${SHELL##*/} --help" ;;
  *) completion_help='hollis completion --help' ;;
esac
printf 'Optional shell completions: run %s for setup steps.\n' "$completion_help"
