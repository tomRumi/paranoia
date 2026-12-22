package broker

// The answer of the model provider is scrubbed of the key the broker added to the request (slice 9C): a provider, or a proxy in front of one, that echoes its credential back (in the body, a
// header, a cookie) must not deliver it to the run. Values are removed in every form a writer can give them (redact.Forms). A streamed body is scrubbed as it passes: only a tail that could
// be the start of a form of the key is held back, so ordinary text is not delayed, and the held tail is let out at the end of the body.

import (
	"bytes"
	"io"
	"net/http"

	"agent_orchestrator/pkg/redact"
)

// scrubResponse removes the key from the response's headers and wraps its body. An answer in an encoding the broker did not undo cannot be checked, so it is refused.
func scrubResponse(resp *http.Response, key string) error {
	if ce := resp.Header.Get("Content-Encoding"); ce != "" && ce != "identity" {
		return errEncodedAnswer
	}
	set := redact.New(key)
	for _, vs := range resp.Header {
		for i, v := range vs {
			vs[i], _ = set.String(v)
		}
	}
	resp.Header.Del("Content-Length")
	resp.ContentLength = -1
	resp.Body = &scrubBody{src: resp.Body, set: set, forms: redact.Forms(key)}
	return nil
}

type scrubBody struct {
	src   io.ReadCloser
	set   *redact.Set
	forms []string
	hold  []byte // a tail that may be the start of the key, not yet let out
	out   []byte // scrubbed bytes ready to be read
	err   error
}

func (b *scrubBody) Close() error { return b.src.Close() }

func (b *scrubBody) Read(p []byte) (int, error) {
	buf := make([]byte, 32<<10)
	for len(b.out) == 0 && b.err == nil {
		n, err := b.src.Read(buf)
		data := append(b.hold, buf[:n]...)
		b.hold = nil
		data, _ = b.set.Bytes(data)
		if err == nil {
			if k := b.partial(data); k > 0 {
				b.hold = append([]byte(nil), data[len(data)-k:]...)
				data = data[:len(data)-k]
			}
		} else {
			b.err = err
		}
		b.out = data
	}
	if len(b.out) == 0 {
		return 0, b.err
	}
	n := copy(p, b.out)
	b.out = b.out[n:]
	return n, nil
}

// partial is the length of the longest tail of data that is a proper prefix of a form of the key.
func (b *scrubBody) partial(data []byte) int {
	best := 0
	for _, f := range b.forms {
		for k := min(len(f)-1, len(data)); k > best; k-- {
			if bytes.HasSuffix(data, []byte(f[:k])) {
				best = k
				break
			}
		}
	}
	return best
}
