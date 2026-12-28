#!/bin/sh
set -eu

cd "$(dirname "$0")/.."
export CGO_ENABLED=0

# Gitignored tmp/ probes must stay out of the root module's ./... patterns.
if [ ! -e tmp/go.mod ]; then
	mkdir -p tmp
	go_version=$(sed -n 's/^go \([0-9][0-9.]*\).*/\1/p' go.mod | head -n 1)
	if [ -z "$go_version" ]; then
		echo "cannot read the go version from go.mod" >&2
		exit 2
	fi
	printf 'module mygozip/tmp\n\ngo %s\n' "$go_version" > tmp/go.mod
	echo "created tmp/go.mod (module mygozip/tmp, go $go_version)"
fi

usage() {
	cat <<'EOF'
usage: scripts/verify.sh <command>

commands:
  test      CGO_ENABLED=0 go test -count=1 ./...
  vet       CGO_ENABLED=0 go vet ./... and go tool mygo vet .
  native    build the MyGo app for the host platform into tmp/verify-native
            (development build; formal signing and notarization need separate configuration and verification)
  engine    run native/scripts/build-macos.sh when it exists (NanaZip engine + worker)
  all       test and vet (default)

exit codes: 0 passed, 1 check failed, 2 unavailable prerequisite
EOF
}

run_test() {
	echo "== CGO_ENABLED=0 go test -count=1 ./..."
	go test -count=1 ./...
}

run_vet() {
	echo "== CGO_ENABLED=0 go vet ./..."
	go vet ./...
	echo "== CGO_ENABLED=0 go tool mygo vet ."
	go tool mygo vet .
}

run_native() {
	echo "== CGO_ENABLED=0 go tool mygo build -skip-dmg -skip-installer -o tmp/verify-native"
	go tool mygo build -skip-dmg -skip-installer -o tmp/verify-native
	echo "note: development build; formal signing and notarization need separate configuration and verification."
}

run_engine() {
	script=native/scripts/build-macos.sh
	if [ ! -x "$script" ]; then
		echo "unavailable: $script is missing or not executable (NanaZip engine build, ticket 04); engine not built, not verified." >&2
		exit 2
	fi
	echo "== $script"
	"$script"
}

command=${1:-all}
case "$command" in
	test) run_test ;;
	vet) run_vet ;;
	native) run_native ;;
	engine) run_engine ;;
	all)
		run_test
		run_vet
		;;
	-h|--help|help) usage ;;
	*)
		usage >&2
		exit 2
		;;
esac
