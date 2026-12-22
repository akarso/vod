package doctor

// SetEUIDForTest makes the checks see uid as the effective user; call the result to restore.
func SetEUIDForTest(uid int) func() {
	old := geteuid
	geteuid = func() int { return uid }
	return func() { geteuid = old }
}
