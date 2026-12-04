package backup

type Error struct {
	Code       string
	Message    string
	Data       any
	HTTPStatus int
}

func (e *Error) Error() string { return e.Message }

func failure(code, message string, status int) *Error {
	return &Error{Code: "backup." + code, Message: message, HTTPStatus: status}
}
