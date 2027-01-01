package contract

// ConnectionGuide walks a person through the console of the provider, up to
// the values the connection needs. Words between two pairs of asterisks are the
// ones to look for on the page. {address} is where Flui calls from. The checks
// go by the key of a field, and their patterns are read the same way by Go and
// by a browser.
type ConnectionGuide struct {
	Needs   string                `json:"needs,omitempty"`
	Steps   []GuideStep           `json:"steps"`
	Checks  map[string]GuideCheck `json:"checks,omitempty"`
	Command *GuideCommand         `json:"command,omitempty"`
	Remove  string                `json:"remove,omitempty"`
}

// GuideStep is one page of the console. An optional one can be passed over.
type GuideStep struct {
	Title    string        `json:"title"`
	Why      string        `json:"why"`
	Do       []GuideAction `json:"do"`
	Shows    *GuideDrawing `json:"shows,omitempty"`
	Fields   []string      `json:"fields,omitempty"`
	Optional bool          `json:"optional,omitempty"`
}

// GuideAction is one thing to do on the page. Paste is a text to put there
// whole, offered with a button that copies it.
type GuideAction struct {
	Text  string     `json:"text"`
	Paste string     `json:"paste,omitempty"`
	Link  *GuideLink `json:"link,omitempty"`
}

type GuideLink struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// GuideDrawing is what the page looks like, with what to copy marked on it.
type GuideDrawing struct {
	Where string     `json:"where"`
	Rows  []GuideRow `json:"rows"`
}

type GuideRow struct {
	Name  string    `json:"name"`
	Value string    `json:"value,omitempty"`
	Mark  GuideMark `json:"mark,omitempty"`
}

// GuideMark is what to do with a row: copy or choose it, or leave it alone.
type GuideMark string

const (
	MarkCopy GuideMark = "copy"
	MarkNot  GuideMark = "not"
)

// GuideCheck says whether a value looks right. A mistake is a value people
// often copy in its place.
type GuideCheck struct {
	Pattern  string         `json:"pattern,omitempty"`
	Example  string         `json:"example,omitempty"`
	Mistakes []GuideMistake `json:"mistakes,omitempty"`
}

type GuideMistake struct {
	Pattern string `json:"pattern"`
	Says    string `json:"says"`
}

// GuideCommand does the same work from a terminal. Finds says where each value
// is in what it prints, and Prints is an example of that.
type GuideCommand struct {
	Open   *GuideLink        `json:"open,omitempty"`
	Does   string            `json:"does"`
	Run    string            `json:"run"`
	Finds  map[string]string `json:"finds"`
	Prints string            `json:"prints"`
}
