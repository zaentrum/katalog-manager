package auth

import "strconv"

// Automation is the caller of a call an automation makes with its pass
// (internal/automation): an automation acts as itself, never as a person
// (change R.C32 of the specification). A principal with one holds no claim of
// a sign-in, carries no role, and may do what the pass's one command asks for
// and nothing else.
type Automation struct {
	// Name is the automation's full name, the pass's sub.
	Name string
	// Run, Step and Call are those of the pass, which make the call's key.
	Run, Step string
	Call      int64
	// Again is the run that makes the call where it repeats one of an older
	// run, Run then being the older one; empty otherwise.
	Again string
	// Command is the one command the pass is for.
	Command string
	// Test is a pass of a test, which changes nothing.
	Test bool
	// Fields are the root fields the request's document asks for
	// ("Mutation.retryStep"): no other is answered.
	Fields map[string]bool
}

// Actor is how a record that names who did something names an automation:
// its full name and the run, and beside them the run that repeats the call.
func (a *Automation) Actor() string {
	s := a.Name + " run " + a.Run
	if a.Again != "" {
		s += " again " + a.Again
	}
	return s
}

// Key is the call's key: the run, the step's path and the call's number.
func (a *Automation) Key() string {
	return a.Run + "/" + a.Step + "/" + strconv.FormatInt(a.Call, 10)
}

// Principal is the automation as a caller.
func (a *Automation) Principal() *Principal {
	return &Principal{Subject: a.Actor(), Automation: a}
}
