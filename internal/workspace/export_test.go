package workspace

// Unexported helpers the external tests (package workspace_test) use.
var (
	StatusPaths = statusPaths
	LiteralPath = literalPath
)

// SetIncludeLimits changes the include caps for one test; the returned func restores them.
func SetIncludeLimits(files int, bytes int64) (restore func()) {
	f, b := maxIncludeFiles, maxIncludeBytes
	maxIncludeFiles, maxIncludeBytes = files, bytes
	return func() { maxIncludeFiles, maxIncludeBytes = f, b }
}

// SetPreviewLimits changes the removal preview budget for one test (0 keeps a limit); the
// returned func restores it.
func SetPreviewLimits(files int, bytes int64) (restore func()) {
	f, b := maxPreviewFiles, maxPreviewBytes
	if files != 0 {
		maxPreviewFiles = files
	}
	if bytes != 0 {
		maxPreviewBytes = bytes
	}
	return func() { maxPreviewFiles, maxPreviewBytes = f, b }
}
