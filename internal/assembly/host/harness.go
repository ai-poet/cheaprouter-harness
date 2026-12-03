// Package host selects the native Node modules shipped by the product.
package host

import "github.com/ai-poet/cheaprouter-harness/internal/node/moduleapi"

// Harness returns the Desktop Node assembly. The Bot roster probe is opt-in.
func Harness() moduleapi.Assembly {
	return moduleapi.Assembly{}
}
