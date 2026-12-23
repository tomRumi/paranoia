package work

// BlockedHead is the start of a long block reason, which the banner shows with the whole text folded; "" for a short one.
func (c *cardPage) BlockedHead() string {
	if len(c.BlockedText) <= 300 {
		return ""
	}
	return firstLine(c.BlockedText, 200)
}
