#!/usr/bin/env bash
# ops/install-console.sh : what the owner reads of an install (journey 1.1). ops/install.sh runs its whole output through this and keeps the full text in its log
# (/var/log/paranoia-install*.log): the console carries the ONE URL the owner needs, the one-time first-run link (the last RESULT line, access_url), and no other address.
#   - the vault keys' block is passed whole (the owner must store it, and it holds no URL);
#   - the RESULT lines are passed (the acceptance reads them); access_url keeps its URL, every other RESULT line says its address without the scheme (host:port, as the log has it with);
#   - any other line that holds a URL (a package source, a download, a service's own banner) is in the log only.
# Reads stdin, writes stdout line by line.
exec awk '
/PARANOIA VAULT KEYS: SHOWN ONCE/ { keys = 1; print; fflush(); next }
keys { print; fflush(); if ($0 ~ /^=+$/) keys = 0; next }
/^RESULT access_url=/ { print; fflush(); next }
/^RESULT / { gsub(/https?:\/\//, ""); print; fflush(); next }
/https?:\/\// { next }
{ print; fflush() }'
