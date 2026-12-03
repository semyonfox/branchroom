#!/usr/bin/env bash
set -euo pipefail

tag=${1:-branchroom-v0.0.0}
if [[ ! "$tag" =~ ^branchroom-v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "Expected a preview tag like branchroom-v0.1.0" >&2
  exit 1
fi

cd "$(dirname "$0")/../.."
export GOOS=linux GOARCH=amd64 CGO_ENABLED=0
export TAGS=bindata GITEA_VERSION="${tag#branchroom-v}"
export GITHUB_REF_TYPE=tag GITHUB_REF_NAME="$tag"
output=dist/branchroom-preview
name=branchroom-linux-amd64
mkdir -p "$output"
# package the checked-in API specs even when checkout timestamps make them look stale
make -o templates/swagger/v1-swagger.generated.json -o templates/swagger/v1-openapi3.generated.json frontend
make generate
rm -f -- "$output/$name"
make EXECUTABLE="$output/$name" EXTRA_GOFLAGS="-trimpath -buildvcs=false" "$output/$name"

binary="$PWD/$output/$name"
(
  cd "$output"
  sha256sum "$name" > "$name.sha256"
  sha256sum -c "$name.sha256"
  stat --format='%n: %s bytes' "$name"
  cat "$name.sha256"
)

umask 077
smoke_dir=$(mktemp -d)
pid=
cleanup() {
  local status=$?
  if [[ -n "$pid" ]]; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  if [[ "$status" -ne 0 && -f "$smoke_dir/server.log" ]]; then
    cat "$smoke_dir/server.log" >&2
  fi
  rm -rf -- "$smoke_dir"
}
trap cleanup EXIT

cd "$smoke_dir"
port=33381
base="https://127.0.0.1:$port"
username=preview-admin
password=$(openssl rand -hex 16)
mkdir restricted
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=127.0.0.1' \
  -addext 'subjectAltName=IP:127.0.0.1' -keyout tls.key -out tls.crt 2>/dev/null
cat > app.ini <<EOF
[server]
PROTOCOL = https
HTTP_ADDR = 127.0.0.1
HTTP_PORT = $port
ROOT_URL = $base/
CERT_FILE = $smoke_dir/tls.crt
KEY_FILE = $smoke_dir/tls.key
[branchroom]
ENABLED = true
RESTRICTED_ROOT = $smoke_dir/restricted
[log]
LEVEL = Warn
EOF
"$binary" web --work-path "$smoke_dir" --config "$smoke_dir/app.ini" > server.log 2>&1 &
pid=$!

request() {
  curl --silent --show-error --fail --max-time 10 --cacert "$smoke_dir/tls.crt" "$@"
}

wait_for() {
  local path=$1
  for ((attempt = 0; attempt < 60; attempt++)); do
    if request "$base$path" > response.html 2>/dev/null; then
      return
    fi
    kill -0 "$pid" || return 1
    sleep 1
  done
  echo "Timed out waiting for $path" >&2
  return 1
}

post_form() {
  local expected=$1 path=$2 status
  shift 2
  status=$(request --cookie cookies --cookie-jar cookies --header "Origin: $base" \
    --output response.html --write-out '%{http_code}' "$@" "$base$path")
  if [[ "$status" != "$expected" ]]; then
    echo "POST $path returned $status, expected $expected" >&2
    return 1
  fi
}

wait_for /
grep -q 'name="db_type"' response.html
stylesheet=$(sed -n 's|.*href="\(/assets/[^"]*\.css[^"]*\)".*|\1|p' response.html | sed -n '1p')
test -n "$stylesheet"
request "$base$stylesheet" > preview.css
test -s preview.css
echo "PASS: installer serves embedded CSS"

post_form 200 / --data db_type=sqlite3 --data-urlencode "db_path=$smoke_dir/data/preview.db" \
  --data app_name=Branchroom --data-urlencode "app_data_path=$smoke_dir/data" \
  --data-urlencode "run_user=$(id -un)" --data "http_port=$port" --data-urlencode "app_url=$base/" \
  --data "admin_name=$username" --data admin_email=preview@example.invalid \
  --data "admin_passwd=$password" --data "admin_confirm_passwd=$password"
grep -q 'id="goto-after-install"' response.html
wait_for /api/v1/version
test -s data/preview.db
echo "PASS: fresh SQLite install"

request --user "$username:$password" "$base/api/v1/user" |
  jq -e --arg user "$username" '.login == $user and .is_admin' >/dev/null
echo "PASS: admin account created"

repo=preview
settings="/$username/$repo/settings/branchroom"
request --user "$username:$password" --header 'Content-Type: application/json' \
  --data '{"name":"preview","auto_init":true,"private":true}' "$base/api/v1/user/repos" >/dev/null
post_form 303 /user/login --data "user_name=$username" --data "password=$password"
post_form 303 "$settings" --data name=preview
request --cookie cookies "$base$settings" > settings.html
scope_id=$(sed -n 's/.*name="scope_id" value="\([0-9]*\)".*/\1/p' settings.html | sort -u)
test -n "$scope_id"
post_form 303 "$settings/workspaces" --data "scope_id=$scope_id"
post_form 303 "$settings/access" --data "scope_id=$scope_id" --data "username=$username" --data access=read_source
request --cookie cookies "$base/$username/$repo/-/branchroom" > handoff.html
clone_url=$(sed -n 's/.*id="branchroom-source-clone-0" value="\([^"]*\)".*/\1/p' handoff.html)
if [[ "$clone_url" != "$base/_branchroom/$username/$repo/"*.git ]]; then
  echo "Handoff did not return a restricted HTTPS clone URL" >&2
  exit 1
fi
echo "PASS: restricted workspace provisioned and clone URL granted"

git_https() {
  local basic_auth
  basic_auth=$(printf '%s' "$username:$password" | base64 -w0)
  git -c "http.sslCAInfo=$smoke_dir/tls.crt" -c "http.extraHeader=Authorization: Basic $basic_auth" \
    -c http.followRedirects=false "$@"
}

public_head=$(git_https ls-remote "$base/$username/$repo.git" HEAD | cut -f1)
git_https clone --quiet "$clone_url" workspace
test "$(git -C workspace rev-parse HEAD)" = "$public_head"
echo "PASS: restricted HTTPS clone matches the source HEAD"
