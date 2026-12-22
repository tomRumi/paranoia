package ready

// SecretsMount is where a run finds its tool credentials (design 6.4: "/run/secrets ro, only tool credentials, on a tmpfs"). Which credentials a run gets, and which file names
// they may have, are the plan's (pkg/domain/environment: Compose, SecretFileName).
const SecretsMount = "/run/secrets"
