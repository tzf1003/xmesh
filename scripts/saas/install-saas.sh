#!/bin/bash
# Version-specific bootstrap. Verify the downloaded script's SHA-256 before running it.
set -eu -o pipefail
umask 077
publisher='@@PUBLISHER@@'
version='@@VERSION@@'
root='@@ROOT@@'
server='' offline='' source_dir='' migrate=false readonly_mode=false launch=true background=false switch_node=false relay=false
fail() { printf 'xmesh-saas: %s\n' "$1" >&2; exit 1; }
while [ "$#" -gt 0 ]; do
  case "$1" in
    --server|--version|--offline|--source)
      [ "$#" -ge 2 ] && [ -n "$2" ] || fail 'Missing argument.'
      case "$1" in
        --server) server=$2 ;;
        --version) [ "$version" = "$2" ] || fail 'Use the installer from the requested release.' ;;
        --offline) offline=$2 ;;
        --source) source_dir=$2 ;;
      esac
      shift 2 ;;
    --migrate) migrate=true; shift ;;
    --switch) switch_node=true; shift ;;
    --relay) relay=true; shift ;;
    --readonly) readonly_mode=true; shift ;;
    --background) background=true; shift ;;
    --no-launch) launch=false; shift ;;
    --help|-h) echo "bash install-saas.sh --server https://mesh.example.com [--version $version] [--migrate | --switch] [--source DIR] [--relay] [--readonly] [--background] [--offline DIR] [--no-launch]"; echo "Default installation offers to take over a classic node after confirmation."; exit 0 ;;
    *) fail 'Unknown argument. See --help.' ;;
  esac
done
if "$switch_node" && { "$migrate" || "$background" || ! "$launch"; }; then
  fail 'Use --switch with --server. Omit --migrate, --background and --no-launch.'
fi
if [ -n "$source_dir" ] && ! "$launch"; then fail '--source requires launching the installer.'; fi
if "$launch"; then
  [[ "$server" =~ ^https://([A-Za-z0-9.-]+|\[[A-Fa-f0-9:]+\])(:[1-9][0-9]{0,4})?/?$ ]] || fail 'Supply an HTTPS origin using --server.'
elif "$migrate" || "$background"; then fail '--migrate and --background require launching connect.'; fi
[[ "$publisher" =~ ^[A-Za-z0-9+/]{68}$ ]] || fail 'Use the published installer with a pinned publisher key.'
case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux) os=linux; command -v python3 >/dev/null || fail 'Linux requires python3 to read the signed manifest.' ;;
  *) fail 'Supported systems are macOS and Linux.' ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) fail 'Unsupported architecture.' ;;
esac
if [ "$os" = darwin ] && [ "$(/usr/sbin/sysctl -n hw.optional.arm64 2>/dev/null || :)" = 1 ]; then arch=arm64; fi
platform="$os-$arch"
name="xmesh-saas-$version-$platform"
tmp=$(mktemp -d "${TMPDIR:-/tmp}/xmesh-saas.XXXXXXXX")
trap 'rm -rf "$tmp"' EXIT
fetch() {
  if [ -n "$offline" ]; then
    [ -f "$offline/$1" ] && [ ! -L "$offline/$1" ] || fail 'Offline asset missing or invalid.'
    cat < "$offline/$1" > "$tmp/$1"
  elif [ -n "$server" ] && curl -qfsS --proto '=https' --connect-timeout 15 --max-time 600 \
      --max-filesize "$2" "${server%/}/saas/$version/${3:-$1}" -o "$tmp/$1"; then
    : # The portal serves the same signed release under shorter client names.
  else
    curl -qfsSL --proto '=https' --proto-redir '=https' --retry 2 --connect-timeout 15 --max-time 600 \
      --max-filesize "$2" "$root/saas-$version/$1" -o "$tmp/$1"
  fi
  [ "$(wc -c < "$tmp/$1")" -le "$2" ] || fail 'Release asset exceeds size limit.'
}
manifest="$tmp/saas-manifest.json"
fetch saas-manifest.json 65536
fetch saas-manifest.json.sig 4096
printf 'publisher ssh-ed25519 %s\n' "$publisher" > "$tmp/allowed_signers"
ssh-keygen -Y verify -f "$tmp/allowed_signers" -I publisher -n xmesh-saas-update -s "$manifest.sig" < "$manifest" >/dev/null || fail 'Check the publisher signature and OpenSSH -Y support.'
if [ "$os" = darwin ]; then
  field() { /usr/bin/plutil -extract "$1" raw -o - "$manifest"; }
  [ "$(field schema_version)" = 1 ] && [ "$(field product)" = xmesh-saas ] && [ "$(field channel)" = saas ] &&
    [ "$(field version)" = "$version" ] && [ "$(field tag)" = "saas-$version" ] &&
    [ "$(field "clients.$platform.name")" = "$name" ] || fail 'Release identity or platform mismatch.'
  size=$(field "clients.$platform.size")
  sha=$(field "clients.$platform.sha256")
else
  fields=$(python3 -I - "$manifest" "$version" "$platform" "$name" <<'PY'
import json, sys
with open(sys.argv[1], encoding='utf-8') as f:
    m = json.load(f)
a = m['clients'].get(sys.argv[3], {})
if (m['schema_version'], m['product'], m['channel'], m['version'], m['tag'], a.get('name')) != (1, 'xmesh-saas', 'saas', sys.argv[2], 'saas-' + sys.argv[2], sys.argv[4]):
    raise SystemExit('Release identity or platform mismatch.')
print(a['size'], a['sha256'])
PY
  )
  read -r size sha <<< "$fields"
fi
[[ "$size" =~ ^[1-9][0-9]{0,8}$ && "$size" -le 536870912 && "$sha" =~ ^[0-9a-f]{64}$ ]] || fail 'Invalid size or SHA-256.'
fetch "$name" "$size" "xmesh-saas-$platform"
[ "$(wc -c < "$tmp/$name")" -eq "$size" ] && [ "$(openssl dgst -sha256 -r "$tmp/$name" | cut -d' ' -f1)" = "$sha" ] || fail 'Client size or SHA-256 mismatch.'
chmod 700 "$tmp/$name"
args=(connect --server "$server")
if "$switch_node"; then
  args=(switch --server "$server")
elif "$launch" && ! "$migrate"; then
  args=(install --server "$server" --offline "$tmp")
fi
if "$relay"; then args+=(--route relay); fi
if "$migrate"; then args+=(--migrate); fi
if [ -n "$source_dir" ]; then args+=(--source "$source_dir"); fi
if "$readonly_mode"; then args+=(--readonly); fi
if "$background"; then args+=(--background); fi
# Normal installation checks for a classic node before publishing any files.
if [ "${args[0]}" = install ]; then
  "$tmp/$name" "${args[@]}"
  exit 0
fi
# Check for existing profiles and ambiguous services before replacing a
# persistent client. The installed binary repeats discovery before consent.
if "$switch_node"; then "$tmp/$name" "${args[@]}" --dry-run >/dev/null; fi
cli=$("$tmp/$name" update --install --offline "$tmp" --version "$version")
[ "$cli" = "${HOME%/}/.local/bin/xmesh-saas" ] && [ -x "$cli" ] && [ ! -L "$cli" ] &&
  [ "$(openssl dgst -sha256 -r "$cli" | cut -d' ' -f1)" = "$sha" ] || fail 'Check the installed client path.'
printf 'xmesh-saas %s  %s\n' "$version" "$cli"
if "$launch"; then
  rm -rf "$tmp"
  trap - EXIT
  exec "$cli" "${args[@]}"
fi
