package querylimit

import "errors"

// Operation is one operation of a document: its kind (query, mutation or
// subscription), its name, and the names of its root fields.
type Operation struct {
	Kind, Name string
	Fields     []string
}

// ErrSpreadAtRoot is a document whose root fields a fragment holds, which
// Operations does not list.
var ErrSpreadAtRoot = errors.New("an operation asks for its root fields by a fragment")

// Operations are a document's operations, read as the limits read it: what
// tells a call that reads from one that changes something (change R.C31).
func Operations(query string) ([]Operation, error) {
	doc, err := parse(query)
	if err != nil {
		return nil, err
	}
	out := make([]Operation, 0, len(doc.ops))
	for _, op := range doc.ops {
		o := Operation{Kind: op.kind, Name: op.name}
		for _, s := range op.sels {
			if !s.field {
				return nil, ErrSpreadAtRoot
			}
			o.Fields = append(o.Fields, s.name)
		}
		out = append(out, o)
	}
	return out, nil
}
