#!/usr/bin/env bash
# drop-keys.sh: a filter for the rig's install output (README step 4). The install prints the vault keys' block (ops/install-keys.sh) to the terminal it was started on, which over ssh is the
# pipe to this host. Put this filter BEFORE the file: `... | ci/acceptance/drop-keys.sh | tee install.log`, so the keys are never written anywhere on this host. A throwaway rig VM's keys are
# not needed afterwards; the block is dropped from its banner to its closing line, every other line passes as it came (the stream is not held back).
exec awk '/PARANOIA VAULT KEYS: SHOWN ONCE/ { skip = 1; next } skip && /^=+$/ { skip = 0; next } !skip { print; fflush() }'
