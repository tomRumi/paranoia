package core

import (
	"bytes"
	"html/template"
)

// Table is what the shared list partial (templates/table.html) draws: one real <table> with a header row, the same markup for every list.
// app.js adds click-to-sort on Sortable columns and drag to move a column; each viewer's column order and last sort stay in that browser, per Key. The rows the server sends stay the truth.
type Table struct {
	Key     string // names the list in each viewer's browser (column order, last sort): one per list
	ID      string // the table element's id, "" for none
	RowKey  string // each row carries data-<RowKey>="<Row.ID>", so a test or a script finds a row by its thing's id
	Columns []Column
	Rows    []Row
	Empty   string // the one row shown when there are none
}

// Column is a header cell; Class goes on the header and on every cell of the column (r: right aligned).
type Column struct {
	Key, Label string
	Sortable   bool
	Class      string
}

// Row is one line: Cells in the order of the Columns; Go makes the whole row a link (the shell's data-go click).
type Row struct {
	ID, Class, Go string
	Cells         []Cell
}

// Cell is finished HTML; Sort is the value a click on the header sorts by when the text is not (a time as a number, say), "" for the text.
type Cell struct {
	HTML template.HTML
	Sort string
}

// Text is a cell of plain text, escaped.
func Text(s string) Cell { return Cell{HTML: template.HTML(template.HTMLEscapeString(s))} }

var tableTpl = template.Must(template.ParseFS(tplFS, "templates/table.html"))

// TableHTML draws a Table; screens call it from their templates as {{table .X}}.
func TableHTML(t Table) template.HTML {
	var b bytes.Buffer
	if err := tableTpl.ExecuteTemplate(&b, "table", t); err != nil {
		return template.HTML("<pre>template error: " + template.HTMLEscapeString(err.Error()) + "</pre>")
	}
	return template.HTML(b.String())
}
