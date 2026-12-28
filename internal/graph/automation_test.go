package graph

import (
	"testing"

	"github.com/zaentrum/katalog-manager/internal/auth"
)

// An automation retires by one command alone: a retry that names the retire
// step refuses it before anything is asked or written, whatever its command's
// document asks for.
func TestAnAutomationIsRefusedARetryOfRetire(t *testing.T) {
	a := auth.Automation{Name: "ops.nightly", Run: "r1", Step: "s1", Call: 1,
		Fields: map[string]bool{"Mutation.retryStep": true, "Mutation.retryFailed": true}}
	// With no pipeline to ask: a call that came further would say so.
	schema := MustSchema(NewResolver(nil, testConfig, Services{}))
	for _, q := range []string{
		`mutation { retryStep(itemId: "m1", step: "retire") { message } }`,
		`mutation { retryFailed(step: "retire") { message } }`,
	} {
		resp := schema.Exec(as(a.Principal()), q, "", nil)
		if len(resp.Errors) != 1 || resp.Errors[0].Extensions["code"] != "refused" {
			t.Errorf("%s: %v", q, resp.Errors)
		}
	}
}

// Behind the gate, which lets an automation send its command's own document
// and no other, its call is answered the root fields that document asks for
// and refused every other one.
func TestAnAutomationIsAnsweredItsCommandsFieldsAlone(t *testing.T) {
	a := auth.Automation{Name: "ops.nightly", Run: "r1", Step: "s1", Call: 1, Fields: map[string]bool{"Query.activity": true}}
	schema := MustSchema(NewResolver(nil, testConfig, Services{}))
	// The resolvers have no store here: a field that did not refuse first
	// would fail some other way.
	for _, q := range []string{
		`{ settings { id } }`,
		`mutation { retryFailed { message } }`,
		`mutation { deleteItem(id: "m1", deleteFiles: true) { deleted } }`,
		`mutation { holdOriginal(id: "m1", hold: false) { hold } }`,
	} {
		resp := schema.Exec(as(a.Principal()), q, "", nil)
		if len(resp.Errors) != 1 || resp.Errors[0].Extensions["code"] != "FORBIDDEN" {
			t.Errorf("%s: %v", q, resp.Errors)
		}
	}
}
