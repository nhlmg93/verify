#!/usr/bin/env bash
# Install an immutable git tree via Go's local module proxy, not a replace or
# workspace. Exercise the files an external project actually receives.
set -euo pipefail
cd "$(dirname "$0")/../.."
ref="${1:-HEAD}"
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT
module=github.com/nhlmg93/verify
version=v0.0.0-check
proxy="$scratch/proxy/$module/@v"
mkdir -p "$proxy" "$scratch/client"/{a,b}
git archive --format=zip --prefix="$module@$version/" "$ref" >"$proxy/$version.zip"
git show "$ref:go.mod" >"$proxy/$version.mod"
printf '{"Version":"%s","Time":"2026-01-01T00:00:00Z"}\n' "$version" >"$proxy/$version.info"
echo "$version" >"$proxy/list"
export GOPROXY="file://$scratch/proxy" GOSUMDB=off GOWORK=off GOFLAGS=-modcacherw
export GOMODCACHE="$scratch/cache" PBT_FAILURE_DIR="$scratch/shared"
unset PBT_REPLAY PBT_REPLAY_FILE PBT_SEED PBT_PROFILE PBT_STATS PBT_MAX_RUNS PBT_MAX_VALUE_CHARS VERIFY_PLANT_BUG
cp examples/go-properties/reverse_test.go "$scratch/client/a/"
cp examples/go-properties/reverse_test.go "$scratch/client/b/"
# Both test binaries deliberately run in one directory, even on Go 1.23
# where ReadBuildInfo may not report a package path.
for pkg in a b; do
    printf '%s\n' 'package reverse_test' 'import ("testing"; "os")' \
        'func TestMain(m *testing.M) { if err:=os.Chdir(".."); err!=nil { panic(err) }; os.Exit(m.Run()) }' \
        >"$scratch/client/$pkg/main_test.go"
done
cd "$scratch/client"
go mod init example.org/consumer
go get "$module/pbt/go@$version"
if VERIFY_PLANT_BUG=1 go test -count=1 ./a >"$scratch/log" 2>&1; then exit 1; fi
grep -F 'Counterexample: []int{0, 1}' "$scratch/log" || { tail -40 "$scratch/log" >&2; exit 1; }
file="$(find "$PBT_FAILURE_DIR" -name TestReverse.jsonl -print -quit)"
test -s "$file"
token="$(awk '/Replay: PBT_REPLAY=tpbt2_/ {sub(/^.*PBT_REPLAY=/,"");print $1; exit}' "$scratch/log")"
if PBT_REPLAY="$token" go test -count=1 ./b >"$scratch/mismatch" 2>&1; then
    echo "package b accepted a's replay token" >&2
    exit 1
fi
grep -q ReplayMismatch "$scratch/mismatch" || { tail -40 "$scratch/mismatch" >&2; exit 1; }
go test -count=1 ./b
test -s "$file" # same test name, different package; must not prune a's witness
go test -count=1 ./a
test ! -e "$file"
echo 'External module: install, package isolation and fix verified.'
