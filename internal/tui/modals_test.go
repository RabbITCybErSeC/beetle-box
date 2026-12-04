package tui

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	teatest "github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
)

func TestConfirmModalRequiresExplicitYes(t *testing.T) {
	harness := apptest.NewHarness(t)
	for _, test := range []struct {
		name string
		key  tea.KeyPressMsg
		want bool
	}{
		{"enter", tea.KeyPressMsg{Code: tea.KeyEnter}, false},
		{"escape", tea.KeyPressMsg{Code: tea.KeyEscape}, false},
		{"no", tea.KeyPressMsg{Code: 'n', Text: "n"}, false},
		{"yes", tea.KeyPressMsg{Code: 'y', Text: "y"}, true},
		{"uppercase", tea.KeyPressMsg{Code: 'Y', Text: "Y"}, false},
		{"quit key", tea.KeyPressMsg{Code: 'q', Text: "q"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			dashboard := newModel(t.Context(), harness.Services)
			dashboard.modal = confirmModal{prompt: "Remove sandbox?", confirm: func() tea.Msg {
				return statusMessage("Confirmed")
			}}
			_, command := dashboard.Update(test.key)
			if (command != nil) != test.want {
				t.Fatalf("confirmation command present = %v, want %v", command != nil, test.want)
			}
			if test.want && command() != statusMessage("Confirmed") {
				t.Fatal("yes did not call the confirmation action")
			}
			if (test.name == "enter" || test.name == "escape" || test.name == "no" || test.want) && dashboard.modal != nil {
				t.Fatal("modal did not close")
			}
		})
	}
}

func TestPathModalConfirmsNonblankPathAndCancels(t *testing.T) {
	harness := apptest.NewHarness(t)
	dashboard := newModel(t.Context(), harness.Services)
	program := teatest.NewTestModel(t, dashboard, teatest.WithInitialTermSize(110, 30),
		teatest.WithProgramOptions(tea.WithColorProfile(colorprofile.ASCII)))
	t.Cleanup(func() { _ = program.Quit() })
	openPath := newPathInputModal("Destination path", func(path string) tea.Msg {
		return statusMessage("Confirmed " + path)
	})
	program.Send(openPath)
	waitForText(t, program, "Destination path")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "Enter a nonblank path")
	program.Type("quit 2")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, program, "Confirmed quit 2")

	program.Send(newPathInputModal("Another path", func(path string) tea.Msg {
		return statusMessage("Unexpected " + path)
	}))
	waitForText(t, program, "Another path")
	program.Type("ignored")
	program.Send(tea.KeyPressMsg{Code: tea.KeyEscape})
	program.Type("q")
	final := program.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(*model)
	if final.status != "Confirmed quit 2" || final.modal != nil {
		t.Fatalf("cancel changed status or left modal open: %q, %T", final.status, final.modal)
	}
}
