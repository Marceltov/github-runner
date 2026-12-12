#!/usr/bin/env bash
# register.sh — add one or more GitHub Actions self-hosted runners
# (DinD-isolated, capacity 1 each) to this host, using a Docker-in-Docker
# sidecar per runner — or, with --macos, native macOS runners.
#
# Usage:
#   ./register.sh --scope org  --org  <ORG_NAME>       --name <runner-name> --labels docker
#   ./register.sh --scope repo --repo <owner>/<repo>   --name <runner-name> --labels docker
#
#   The final runner name is auto-prefixed with this machine's hostname
#   (e.g. --name builder-01 on host "my-host" registers as
#   "my-host-builder-01"), so names stay unique across machines.
#
# Pass --count N to register N runners instead of one. --name is then used
# as a prefix rather than verbatim, auto-numbered after whatever already
# exists on GitHub matching <hostname>-<name>-NN — so growing an existing
# fleet from this host never collides with runners it already registered
# (e.g. with my-host-builder-01..03 already up, --name builder --count 2
# registers my-host-builder-04 and -05). Without --count, --name is used
# verbatim (after hostname-prefixing) exactly as a single ./register.sh call
# always has.
#
# Optional flags:
#   --pat-name <VAR>  name of the .env variable holding the PAT (default: GH_PAT)
#                      use this to pick between multiple stored PATs, one per org/owner
#   --token <PAT>     use this PAT directly instead of reading .env at all
#   --group <name>    runner group (org scope only, default: Default)
#   --ephemeral       run one job then de-register (fresh container next run)
#   --image <image>   runner image (default: myoung34/github-runner:ubuntu-noble)
#   --count <N>       register N runners, auto-numbered (see above)
#   --macos           a native macOS runner instead of a Docker one (see below)
#   --runner-version <X.Y.Z>  actions/runner release for --macos (default: latest)
#
# --macos (macOS hosts only) is for jobs that need macOS itself — Xcode,
# simulators, codesigning — which no Linux container can give them. It
# downloads GitHub's actions/runner build for this Mac into runners/<name>/
# (SHA-256 checked against the release notes) and runs it as a per-user
# LaunchAgent (com.github-runner.<name>) through macos-runner.sh, which
# registers it again before every job when --ephemeral is set. GitHub adds the
# labels self-hosted, macOS and ARM64 (or X64) itself. Jobs run directly on
# the host as the logged-in user, with no container around them: see "Native
# macOS runners" in DEPLOYMENT.md before you register one.
#
# Requires a GitHub PAT in ./.env (see .env.example), one variable per org/owner
# you register against, e.g.:
#   GH_PAT=...                for the default org/owner
#   GH_PAT_MYORG=...          for another org/owner, via --pat-name GH_PAT_MYORG
# Each PAT needs:
#   org scope:  Organization permissions -> Self-hosted runners: Read and write
#   repo scope: Repository permissions   -> Administration: Read and write
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR"

scope=""
org=""
repo=""
name=""
labels=""
token=""
pat_name="GH_PAT"
group="Default"
ephemeral=""
image="myoung34/github-runner:ubuntu-noble"
count=""
macos=""
runner_version=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --scope)
      scope="$2"; shift 2
      ;;
    --org)
      org="$2"; shift 2
      ;;
    --repo)
      repo="$2"; shift 2
      ;;
    --name)
      name="$2"; shift 2
      ;;
    --labels)
      labels="$2"; shift 2
      ;;
    --token)
      token="$2"; shift 2
      ;;
    --pat-name)
      pat_name="$2"; shift 2
      ;;
    --group)
      group="$2"; shift 2
      ;;
    --ephemeral)
      ephemeral="true"; shift 1
      ;;
    --image)
      image="$2"; shift 2
      ;;
    --count)
      count="$2"; shift 2
      ;;
    --macos)
      macos="true"; shift 1
      ;;
    --runner-version)
      runner_version="$2"; shift 2
      ;;
    *)
      echo "Unknown argument: $1" >&2; exit 1
      ;;
  esac
done

[[ -z "$scope" ]] && {
  echo "Missing --scope org|repo" >&2; exit 1
}
[[ -z "$name" ]] && {
  echo "Missing --name <runner-name>" >&2; exit 1
}
[[ -z "$labels" ]] && {
  echo "Missing --labels a,b,c" >&2; exit 1
}
[[ "$name" =~ ^[a-zA-Z0-9_-]+$ ]] || {
  echo "--name must contain only letters, digits, - and _" >&2; exit 1
}
if [[ -n "$macos" ]]; then
  [[ "$(uname -s)" == "Darwin" ]] || {
    echo "--macos registers a native macOS runner and only works on macOS." >&2; exit 1
  }
  [[ "$image" == "myoung34/github-runner:ubuntu-noble" ]] || {
    echo "--image is for Docker runners; a --macos runner has no image." >&2; exit 1
  }
fi
if [[ -n "$runner_version" ]]; then
  [[ -n "$macos" ]] || {
    echo "--runner-version only applies to --macos" >&2; exit 1
  }
  [[ "$runner_version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || {
    echo "--runner-version must look like 2.339.0" >&2; exit 1
  }
fi
if [[ -n "$count" ]]; then
  [[ "$count" =~ ^[0-9]+$ && "$count" -gt 0 ]] || {
    echo "--count must be a positive integer" >&2; exit 1
  }
fi

hostname_slug="$(hostname -s 2>/dev/null | tr '[:upper:]' '[:lower:]' | tr -c 'a-z0-9' '-' | sed -E 's/-+/-/g; s/^-+//; s/-+$//')"
[[ -n "$hostname_slug" ]] && name="${hostname_slug}-${name}"

case "$scope" in
  org) [[ -z "$org" ]] && {
    echo "Missing --org <ORG_NAME> for --scope org" >&2; exit 1
  } ;;
  repo) [[ -z "$repo" ]] && {
    echo "Missing --repo <owner>/<repo> for --scope repo" >&2; exit 1
  } ;;
  *)
    echo "--scope must be 'org' or 'repo'" >&2; exit 1
    ;;
esac

[[ "$pat_name" =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || {
  echo "--pat-name must be a valid env var name" >&2; exit 1
}

if [[ -z "$token" ]]; then
  [[ -f .env ]] || {
    echo "No $SCRIPT_DIR/.env found. Copy .env.example and set $pat_name, or pass --token." >&2; exit 1
  }
  token="$(grep -E "^${pat_name}=" .env | head -n1 | cut -d= -f2-)"
fi
[[ -z "$token" ]] && {
  echo "No PAT found for '$pat_name' in $SCRIPT_DIR/.env (or pass --token directly). See .env.example." >&2; exit 1
}

if [[ "$scope" == "org" ]]; then
  runners_url="https://api.github.com/orgs/${org}/actions/runners"
else
  runners_url="https://api.github.com/repos/${repo}/actions/runners"
fi

echo "==> Checking PAT against $runners_url"
runners_json="$(curl -sf -H "Authorization: Bearer ${token}" -H "Accept: application/vnd.github+json" "${runners_url}?per_page=100")" \
  || {
    echo "GitHub API check failed — verify the PAT and its permissions." >&2; exit 1
  }

names=()
if [[ -n "$count" ]]; then
  max_existing="$(echo "$runners_json" | python3 -c "
import json, re, sys
prefix = sys.argv[1]
pattern = re.compile(r'^' + re.escape(prefix) + r'-([0-9]+)\$')
data = json.load(sys.stdin)
max_n = 0
for r in data.get('runners', []):
    m = pattern.match(r['name'])
    if m:
        max_n = max(max_n, int(m.group(1)))
print(max_n)
" "$name")"
  start=$((max_existing + 1))
  end=$((max_existing + count))
  width=${#end}
  [[ $width -lt 2 ]] && width=2
  echo "==> Highest existing '${name}-NN' suffix: ${max_existing}. Registering ${count} new runner(s): $(printf "%0${width}d" "$start")..$(printf "%0${width}d" "$end")"
  for ((n = start; n <= end; n++)); do
    names+=("${name}-$(printf "%0${width}d" "$n")")
  done
else
  names=("$name")
fi

repo_url=""
[[ "$scope" == "repo" ]] && repo_url="https://github.com/${repo}"

# --macos: fetch the actions/runner tarball once for every runner registered
# by this call, and check it against the SHA-256 the release notes publish.
macos_tarball=""
if [[ -n "$macos" ]]; then
  case "$(uname -m)" in
    arm64) runner_platform="osx-arm64" ;;
    x86_64) runner_platform="osx-x64" ;;
    *)
      echo "Unsupported Mac architecture: $(uname -m)" >&2; exit 1
      ;;
  esac
  if [[ -n "$runner_version" ]]; then
    release_url="https://api.github.com/repos/actions/runner/releases/tags/v${runner_version}"
  else
    release_url="https://api.github.com/repos/actions/runner/releases/latest"
  fi
  release_json="$(curl -sf -H "Authorization: Bearer ${token}" -H "Accept: application/vnd.github+json" "$release_url")" || {
    echo "Could not read $release_url" >&2; exit 1
  }
  read -r runner_version expected_sha < <(echo "$release_json" | python3 -c "
import json, re, sys
platform = sys.argv[1]
r = json.load(sys.stdin)
m = re.search(r'BEGIN SHA ' + re.escape(platform) + r' -->\s*([0-9a-f]{64})', r.get('body') or '')
print(r['tag_name'].lstrip('v'), m.group(1) if m else '')
" "$runner_platform")
  [[ -n "$expected_sha" ]] || {
    echo "No SHA-256 for ${runner_platform} in the release notes of actions/runner v${runner_version}" >&2; exit 1
  }
  mkdir -p runners
  macos_tarball="runners/.actions-runner-${runner_platform}-${runner_version}.tar.gz"
  if [[ ! -f "$macos_tarball" ]]; then
    echo "==> Downloading actions/runner v${runner_version} (${runner_platform})"
    curl -sfL -o "${macos_tarball}.part" \
      "https://github.com/actions/runner/releases/download/v${runner_version}/actions-runner-${runner_platform}-${runner_version}.tar.gz"
    mv "${macos_tarball}.part" "$macos_tarball"
  fi
  actual_sha="$(shasum -a 256 "$macos_tarball" | cut -d' ' -f1)"
  [[ "$actual_sha" == "$expected_sha" ]] || {
    rm -f "$macos_tarball"
    echo "SHA-256 mismatch for actions/runner v${runner_version}: expected ${expected_sha}, got ${actual_sha}" >&2; exit 1
  }
fi

# --macos: unpack the runner, install its LaunchAgent and start it.
setup_macos_runner() {
  local runner_name="$1" runner_dir="$2"
  local abs_dir label plist log domain
  abs_dir="$(cd "$runner_dir" && pwd)"
  label="com.github-runner.${runner_name}"
  plist="$HOME/Library/LaunchAgents/${label}.plist"
  log="$HOME/Library/Logs/github-runner-${runner_name}.log"
  domain="gui/$(id -u)"

  mkdir -p "$runner_dir/runner" "$runner_dir/work" "$HOME/Library/LaunchAgents" "$HOME/Library/Logs"
  tar -xzf "$macos_tarball" -C "$runner_dir/runner"
  cp macos-runner.sh "$runner_dir/macos-runner.sh"
  chmod +x "$runner_dir/macos-runner.sh"

  # launchd's PATH is minimal; give jobs Homebrew's too, as a login shell has.
  cat >"$plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>${label}</string>
    <key>ProgramArguments</key>
    <array>
        <string>/bin/bash</string>
        <string>${abs_dir}/macos-runner.sh</string>
    </array>
    <key>WorkingDirectory</key>
    <string>${abs_dir}</string>
    <key>EnvironmentVariables</key>
    <dict>
        <key>PATH</key>
        <string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
    </dict>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <true/>
    <key>ThrottleInterval</key>
    <integer>30</integer>
    <key>ProcessType</key>
    <string>Interactive</string>
    <key>StandardOutPath</key>
    <string>${log}</string>
    <key>StandardErrorPath</key>
    <string>${log}</string>
</dict>
</plist>
EOF

  echo "==> Starting LaunchAgent ${label}"
  launchctl bootout "$domain" "$plist" 2>/dev/null || true
  launchctl bootstrap "$domain" "$plist"
  launchctl enable "${domain}/${label}"

  cat <<EOF

Runner '${runner_name}' starting (native macOS). Check registration with:
  tail -f ${log}

Remove it later with:
  ./deregister.sh ${runner_name}
EOF
}

for runner_name in "${names[@]}"; do
  runner_dir="runners/$runner_name"
  [[ -e "$runner_dir" ]] && {
    echo "runners/$runner_name already exists — pick a different --name, or run ./deregister.sh $runner_name first." >&2; exit 1
  }

  echo
  echo "==> Creating $runner_dir"
  if [[ -n "$macos" ]]; then
    mkdir -p "$runner_dir"
    cat >"$runner_dir/.env" <<EOF
ACCESS_TOKEN=${token}
RUNNER_SCOPE=${scope}
ORG_NAME=${org}
REPO_URL=${repo_url}
RUNNER_NAME=${runner_name}
RUNNER_GROUP=${group}
LABELS=${labels}
RUNNER_KIND=macos
RUNNER_VERSION=${runner_version}
EPHEMERAL=${ephemeral}
EOF
    chmod 600 "$runner_dir/.env"
    setup_macos_runner "$runner_name" "$runner_dir"
    continue
  fi
  mkdir -p "$runner_dir/data"
  cp runner-template/docker-compose.yaml "$runner_dir/docker-compose.yaml"
  cp job-completed-hook.sh "$runner_dir/job-completed-hook.sh"
  chmod +x "$runner_dir/job-completed-hook.sh"

  cat >"$runner_dir/.env" <<EOF
ACCESS_TOKEN=${token}
RUNNER_SCOPE=${scope}
ORG_NAME=${org}
REPO_URL=${repo_url}
RUNNER_NAME=${runner_name}
RUNNER_GROUP=${group}
LABELS=${labels}
RUNNER_IMAGE=${image}
# myoung34/github-runner checks "-n \$EPHEMERAL" (set to anything = true), not
# its value — must be left empty rather than "false" to mean non-ephemeral.
EPHEMERAL=${ephemeral}
EOF
  chmod 600 "$runner_dir/.env"

  echo "==> Ensuring shared network + registry mirror are up"
  docker compose up -d

  echo "==> Starting dind-${runner_name} / runner-${runner_name}"
  docker compose -f "$runner_dir/docker-compose.yaml" --env-file "$runner_dir/.env" up -d

  cat <<EOF

Runner '${runner_name}' starting. Check registration with:
  docker compose -f $runner_dir/docker-compose.yaml --env-file $runner_dir/.env logs -f runner

Remove it later with:
  ./deregister.sh ${runner_name}
EOF
done
