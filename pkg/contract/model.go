package contract

// ModelRoute is the path on a run's broker socket that proxies the model API when the broker holds the run's key (slice 9C); the harness's base URL is its loopback address plus this.
const ModelRoute = "/model"
