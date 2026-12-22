//go:build !breakfixture

package launcher

import "encoding/json"

// rawResult is only a rail of the test build; the product build never reads a result this way.
func rawResult(string) json.RawMessage { return nil }
