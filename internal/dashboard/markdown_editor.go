package dashboard

import (
	"fmt"
	"io"
	"os"
	"os/exec"
)

// editMarkdown edits a disposable document copy; only the supervisor can save
// published bytes or change approval state.
func (d *Dashboard) editMarkdown(content, pattern string) (string, bool) {
	file, err := os.CreateTemp("", pattern)
	if err != nil {
		d.status.SetText("Whirlwind | cannot open editor: " + err.Error())
		return "", false
	}
	defer func() { _ = os.Remove(file.Name()) }()
	if err := d.runVim(file, content, "markdown", false); err != nil {
		d.status.SetText("Whirlwind | editor closed without submitting changes")
		return "", false
	}
	input, err := os.Open(file.Name())
	if err != nil {
		d.status.SetText("Whirlwind | cannot read edited document: " + err.Error())
		return "", false
	}
	defer func() { _ = input.Close() }()
	edited, err := io.ReadAll(io.LimitReader(input, 512*1024+1))
	if err != nil || len(edited) > 512*1024 {
		d.status.SetText("Whirlwind | edited document cannot exceed 512 KiB")
		return "", false
	}
	if string(edited) == content {
		d.status.SetText("Whirlwind | document unchanged")
		return "", false
	}
	return string(edited), true
}

func (d *Dashboard) viewVim(content, pattern, filetype string) error {
	file, err := os.CreateTemp("", pattern)
	if err != nil {
		return err
	}
	defer d.removeEditorFile(file.Name())
	return d.runVim(file, content, filetype, true)
}

func (d *Dashboard) runMarkdownVim(file *os.File, content string) error {
	return d.launchVim(file, content, "-n", "-c", "setlocal filetype=markdown", "-c", "syntax enable")
}

func (d *Dashboard) runVim(file *os.File, content, filetype string, readOnly bool) error {
	flags := []string{"-Nu", "NONE", "-i", "NONE", "-n", "--cmd", "set nomodeline",
		"-c", "set runtimepath=$VIMRUNTIME", "-c", "setlocal nofixendofline filetype=" + filetype,
		"-c", "syntax enable"}
	if readOnly {
		flags = append(flags, "-R", "-M")
	}
	return d.launchVim(file, content, flags...)
}

func (d *Dashboard) launchVim(file *os.File, content string, flags ...string) error {
	_, err := file.WriteString(content)
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if !d.Suspend(func() {
		command := exec.Command("vim", append(flags, "--", file.Name())...)
		command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
		err = command.Run()
	}) {
		return fmt.Errorf("terminal cannot be suspended")
	}
	return err
}
