# sourced: the stack the walled scenarios need (Postgres, the wall squid with its stand-in outside host, the broker binary, the engine driver)
set -u
export XDG_RUNTIME_DIR=/run/user/$(id -u)
go build -o bin/ ./cmd/... && go build -o bin/engd ./ci/engine/engd || { echo "build failed"; exit 1; }
ci/stack need pg images wall >/dev/null 2>&1 || { echo "the stack did not come up"; exit 1; }
