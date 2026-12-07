package main

import (
	"strings"
	"testing"
)

// The agent guide keeps its OAuth login recipe: an agent reads the device
// code from `config login --format json` and shows it to the person.
func TestAgentHelp_DocumentsOAuthLogin(t *testing.T) {
	for _, want := range []string{"omni config login", "--format json", "verification_uri_complete", "user_code", "login.err", "browser login.", "OMNI_API_TOKEN", `login.err is {"error"`, `"status": 403`} {
		if !strings.Contains(agentHelpText, want) {
			t.Errorf("agent help doesn't mention %q", want)
		}
	}
}

// The agent guide points app authors at the runtime reference before they
// write app HTML, so agents that orient from `omni agent-help` find it (#135).
func TestAgentHelp_PointsToAppRuntime(t *testing.T) {
	for _, want := range []string{"omni apps runtime", "--sections", "put-app-auto-draft", "--html @app.html", "patch-app-auto-draft", "--html-edits @edits.json"} {
		if !strings.Contains(agentHelpText, want) {
			t.Errorf("agent help doesn't mention %q", want)
		}
	}
}
