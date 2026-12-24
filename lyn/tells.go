package lyn

import (
	"fmt"
	"net/http"

	"github.com/lynjsx/lyn-go/internal/localvisitor"
	"github.com/lynjsx/lyn-go/internal/mask"
)

// tellsErrors reports whether this visitor may read what went wrong: only in development, and only in a browser on
// the developer's computer, by the rule that Lyn Studio uses. A tunnel or a phone in the network gets what
// production gives. (An *RpcError is meant for the visitor: everybody gets its message.)
func tellsErrors(debug bool, r *http.Request) bool {
	return debug && !IsProduction() && localvisitor.IsDeveloper(r)
}

// plainServerError is the text of an error page without details. In development it says where they are.
func plainServerError() string {
	if IsProduction() {
		return "Internal server error"
	}
	return "Something went wrong. The details are in the terminal of the development server, and in a browser on the developer's own computer."
}

// logError is the text of an error or a panic for the log: on one line, without the passwords in it.
func logError(v any) string {
	return logText(mask.Secrets(fmt.Sprint(v)))
}
