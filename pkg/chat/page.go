package chat

// PageRef is the page of the app a message was sent from, as the app checked it. It is stored with the message and drawn under it.
type PageRef struct {
	Path    string `json:"path"`
	Title   string `json:"title,omitempty"`
	Project string `json:"project,omitempty"`
	Card    string `json:"card,omitempty"`
	// Told is what the turn is told of the page, in front of the message. It is not stored: the message body stays what the owner wrote.
	Told string `json:"-"`
}
