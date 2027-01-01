package fixed

// ClearOverflow is a deprecated no-op retained for backwards compatibility.
// Synthesis-filter overflow recovery now tracks saturation locally within the
// synthesis pass, eliminating package-global mutable state and preventing data
// races across concurrent streams.
func ClearOverflow() {}

// Overflow is a deprecated stub retained for backwards compatibility.
func Overflow() bool {
	return false
}

// setOverflow is a no-op stub retained for internal fixed-point call sites.
func setOverflow() {}
