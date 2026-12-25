package configurator

// SetAfterRemoveRead is SetAfterMergeRead for Remove.
func SetAfterRemoveRead(f func()) (restore func()) {
	old := afterMergeRead
	afterMergeRead = f
	return func() { afterMergeRead = old }
}
