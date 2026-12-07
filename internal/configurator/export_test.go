package configurator

// SetAfterRemoveRead is SetAfterMergeRead for Remove.
func SetAfterRemoveRead(f func()) (restore func()) {
	old := afterMergeRead
	afterMergeRead = f
	return func() { afterMergeRead = old }
}

// SetAfterMergeRead installs a hook that runs between the read of a client
// config and its write, and returns the function that restores the old one.
func SetAfterMergeRead(f func()) (restore func()) {
	old := afterMergeRead
	afterMergeRead = f
	return func() { afterMergeRead = old }
}
