package docker_control

// Bool returns a pointer to v, for Docker API fields that take *bool.
func Bool(v bool) *bool { return &v }
