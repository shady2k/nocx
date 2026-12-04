//go:build !(linux && cgo && gtk3 && !android && !server)

package desktopdialog

// PromptSaveFile runs the initialized desktop's native save prompt.
func PromptSaveFile(prompt func() (string, error)) (string, error) {
	return prompt()
}
