# Mount projects: add and replace values, see names and versions, never read a value back (the app's secrets screen, via the broker's separate writer).
# delete on metadata: a project's delete (provision.Delete) removes its entries for good, through the broker's purge (pkg/broker purge.go).
path "projects/data/*"     { capabilities = ["create", "update"] }
path "projects/metadata"   { capabilities = ["list"] }
path "projects/metadata/*" { capabilities = ["list", "read", "delete"] }
