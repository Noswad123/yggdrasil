package collect

// applyFSResult deliberately includes staging and directory effects. It is not
// a transaction receipt and must never be used as authority to replay an apply.
type applyFSResult struct {
	Paths       []ApplyPathResult
	Directories []ApplyPathResult
	Effects     bool
}
