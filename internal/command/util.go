package command

import (
	"io"
	"log"

	hcli "github.com/hashicorp/cli"
)

type commandErrorWriter struct {
	ui hcli.Ui
}

func (w commandErrorWriter) Write(p []byte) (int, error) {
	w.ui.Error(string(p))
	return len(p), nil
}

func newLogger(stderr io.Writer) *log.Logger {
	return log.New(stderr, "", log.LstdFlags)
}
