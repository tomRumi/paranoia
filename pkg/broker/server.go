package broker

import (
	"net/http"
	"time"
)

// idleTimeout is how long a keep-alive connection of any server of the broker may sit idle before the server closes it. Without it a client that opens connections and leaves them (a
// transport built per call, never closed: the leak that left the live broker holding about 2,700 descriptors) keeps each for ever. A request in flight, a stream included, is not idle.
var idleTimeout = 2 * time.Minute

// NewHTTPServer is the ONE way the broker's processes build an HTTP server (the admin socket, a run's socket, the webhook listener): the header timeout and the idle timeout are set
// here and nowhere else. TestEveryHTTPServerOfTheBrokerIsBuiltByNewHTTPServer keeps a server built by hand from coming back.
func NewHTTPServer(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: idleTimeout}
}
