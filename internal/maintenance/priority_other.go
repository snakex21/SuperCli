//go:build !windows

package maintenance

// Background is a no-op where no background processing mode exists.
func Background() func() { return func() {} }
