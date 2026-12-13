package objects

type ErrorResponse struct {
	Error Error `json:"error"`
}

type Error struct {
	Type string `json:"type"`
	// Code is a stable machine-readable reason, such as "mfa_required"; most errors leave it empty.
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
}
