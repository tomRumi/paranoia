# Where the shared skills come from

- sw-dev, engine-hardening and agent-factory-practices are copies from the author's own skill collection, made generic: they name no project, site or person (`ci/generic-names.sh`).
- ci-pipeline is an unchanged copy of the skill `ci-pipeline` in the author's skill library (the source `library`): git tree `8959e208ebe058bb72f4091dfac4cc4c3a995b43` (`git rev-parse HEAD:seed/shared/skills/ci-pipeline`). Change it in the library first, then copy it again. Its `templates/select.py` is a template for a project's own CI, which Paranoia never runs.
- paranoia-admin is written for the product: the deputy-owner's guide to the GUI. Its menu paths and labels are quoted from the pages.
- project-setup is written for the product: how the deputy-owner sets up a project with the owner. It names the deputy-owner's actions and the pages; a test holds each name to the code (`pkg/deputy/actions/projectsetup_test.go`).

Which agent gets which skill at first is in `roles.json`. After that it is a list in the agent's Config: the seed sets it only where it is empty. A skill the product adds for a role later is named in `added.json` too: an installed agent gets it once with the update, and a skill the owner takes away stays away. Neither way gives an agent a skill whose name its own list, or a project's or template's list, takes from another source, because a run cannot hold two skills of one name; the history says so once, and it is not tried again. Like the agents' instructions, the lists are defaults the owner may change.
