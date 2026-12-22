//go:build !breakfixture

// Package naive holds the switches of the A10 proof (ci/engine/breakfix.sh): each guard rail of the engine can be switched off by name, so the test suite can be
// shown to go RED without it. In a normal build On is a constant false and every switched-off branch is removed by the compiler. Never built into the product.
package naive

// On reports whether the named guard rail is switched off. Always false in a normal build.
func On(string) bool { return false }
