package command

import (
	"io"
	"log"

	"github.com/rselbach/bore/internal/cli"
)

type commandErrorWriter struct {
	ui cli.Ui
}

func (w commandErrorWriter) Write(p []byte) (int, error) {
	w.ui.Error(string(p))
	return len(p), nil
}

func newLogger(stderr io.Writer) *log.Logger {
	return log.New(stderr, "", log.LstdFlags)
}
