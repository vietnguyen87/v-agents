package workspace

// CheckPath resolves p and refuses it outside the allowed folders.
func (m *Manager) CheckPath(p string) (string, error) { return m.guard.Check(p) }
