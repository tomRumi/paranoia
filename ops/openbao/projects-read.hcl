# Mount projects: read values (the broker). No write, no delete.
path "projects/data/*"     { capabilities = ["read"] }
path "projects/metadata"   { capabilities = ["list"] }
path "projects/metadata/*" { capabilities = ["list", "read"] }
