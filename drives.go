package main

// Drive is a memory stick (or card, or USB disk) that is plugged in now.
type Drive struct {
	Root  string // "E:\"
	Key   string // stays the same whichever socket or letter it gets
	Label string // the name Windows shows
	Size  int64
}
