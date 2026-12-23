# Where the shared skills come from

- sw-dev, engine-hardening and agent-factory-practices are copies from the author's own skill collection, made generic: they name no project, site or person (`ci/generic-names.sh`).
- paranoia-admin is written for the product: the deputy-owner's guide to the GUI. Its menu paths and labels are quoted from the pages.
- project-setup is written for the product: how the deputy-owner sets up a project with the owner. It names the deputy-owner's actions and the pages; a test holds each name to the code (`pkg/deputy/actions/projectsetup_test.go`).

Which agent gets which skill at first is in `roles.json`. After that it is a list in the agent's Config: the seed sets it only where it is empty. A skill the product adds for a role later is named in `added.json` too: an installed agent gets it once with the update, and a skill the owner takes away stays away. Like the agents' instructions, the lists are defaults the owner may change.
