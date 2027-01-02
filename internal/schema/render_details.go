package schema

import (
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgtype/zeronull"

	"github.com/a-lafon/postgres-steward-mcp/internal/config"
	"github.com/a-lafon/postgres-steward-mcp/internal/format"
)

// definitionCells is how many --max-cell widths a view, check or index definition may take before it is shortened.
const definitionCells = 10

// fkActions names the pg_constraint action codes; "a" (no action) is not shown.
var fkActions = map[string]string{"r": "RESTRICT", "c": "CASCADE", "n": "SET NULL", "d": "SET DEFAULT"}

func renderDetails(d objectDetails, cfg *config.Config) string {
	var lines []string
	switch d.Type {
	case "table":
		lines = tableLines(d, cfg.MaxCell)
	case "view":
		lines = viewLines(d, cfg.MaxCell)
	case "sequence":
		lines = []string{sequenceLine(d)}
	default:
		lines = []string{extensionLine(d, cfg.MaxCell)}
	}
	for i := range lines { // the definition of a view is already cut into its lines
		lines[i] = format.OneLine(lines[i])
	}
	return format.Fit(lines, cfg.MaxBytes, 0)
}

// oneLine keeps a comment on its line.
var oneLine = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ")

func commentSuffix(c zeronull.Text, maxCell int) string {
	if c == "" {
		return ""
	}
	return " -- " + format.Shorten(oneLine.Replace(string(c)), maxCell)
}

// qualify writes name with its schema only when the schema differs from home.
func qualify(home, schema, name string) string {
	if schema == home {
		return name
	}
	return schema + "." + name
}

func rowsText(rows *int64) string {
	if rows == nil {
		return "rows unknown"
	}
	return "~" + format.Approx(*rows) + " rows"
}

func tableLines(d objectDetails, maxCell int) []string {
	r := d.Relation
	head := fmt.Sprintf("table %s.%s", d.Schema, d.Name)
	if r.Kind == "f" {
		head = "foreign " + head
	}
	if r.ParentName != "" {
		head += fmt.Sprintf(" (partition of %s %s)", qualify(d.Schema, string(r.ParentSchema), string(r.ParentName)), r.Bound)
	}
	if r.PartitionKey != "" {
		head += fmt.Sprintf(" (partitioned by %s)", r.PartitionKey)
	}
	head += fmt.Sprintf(": %s, %s", rowsText(r.Rows), format.Size(r.TableSize))
	if r.IndexSize > 0 {
		head += fmt.Sprintf(" + %s indexes", format.Size(r.IndexSize))
	}
	lines := []string{head + commentSuffix(r.Comment, maxCell)}

	pk := map[string]bool{}
	fk := map[string]constraint{} // the foreign key written on the line of its column
	var foreignKeys, indexes, checks, exclusions, partitions, references, triggers []string
	for _, c := range d.Constraints {
		line := c.Name + " " + format.Shorten(c.Def, maxCell*definitionCells)
		switch {
		case c.Type == "c":
			checks = append(checks, line)
		case c.Type == "x":
			exclusions = append(exclusions, line)
		case c.Type == "p" && len(c.Columns) == 1:
			pk[c.Columns[0]] = true
		case c.Type == "f" && len(c.Columns) == 1 && fk[c.Columns[0]].Name == "":
			fk[c.Columns[0]] = c
		case c.Type == "f":
			foreignKeys = append(foreignKeys, line)
		}
	}
	for _, c := range d.Columns {
		lines = append(lines, "  "+columnLine(d.Schema, c, pk[c.Name], fk[c.Name], maxCell))
	}
	for _, i := range d.Indexes {
		_, def, _ := strings.Cut(i.Def, " USING ")
		line := i.Name + " " + format.Shorten(def, maxCell*definitionCells)
		if i.Primary {
			line += " PK"
		} else if i.Unique {
			line += " UNIQUE"
		}
		if !i.Valid {
			line += " INVALID"
		}
		indexes = append(indexes, line)
	}
	// A table has either partitions, each with a bound, or children by classic inheritance, which psql calls
	// child tables and which have none.
	partitionsTitle := "child tables:"
	for _, p := range d.Partitions {
		line := qualify(d.Schema, p.Schema, p.Name)
		if p.Bound != "" {
			line += " " + p.Bound
			partitionsTitle = "partitions:"
		}
		partitions = append(partitions, line)
	}
	for _, ref := range d.ReferencedBy {
		columns := "(" + strings.Join(ref.Columns, ", ") + ")"
		if len(ref.Columns) == 1 {
			columns = "." + ref.Columns[0]
		}
		references = append(references, qualify(d.Schema, ref.Schema, ref.Table)+columns)
	}
	for _, t := range d.Triggers {
		triggers = append(triggers, t.Name+" "+triggerText(t.Type)+triggerStates[t.Enabled])
	}

	lines = appendSection(lines, "foreign keys:", foreignKeys)
	lines = appendSection(lines, "indexes:", indexes)
	lines = appendSection(lines, "checks:", checks)
	lines = appendSection(lines, "exclusion constraints:", exclusions)
	lines = appendSection(lines, partitionsTitle, partitions)
	if len(references) > 0 {
		lines = append(lines, "referenced by: "+strings.Join(references, ", "))
	}
	return appendSection(lines, "triggers:", triggers)
}

// appendSection adds a section title and its indented items, nothing when there are no items.
func appendSection(lines []string, title string, items []string) []string {
	if len(items) == 0 {
		return lines
	}
	lines = append(lines, title)
	for _, it := range items {
		lines = append(lines, "  "+it)
	}
	return lines
}

// columnLine writes name, type, PK, NOT NULL, default or generation, single-column foreign key and comment.
func columnLine(schema string, c column, pk bool, fk constraint, maxCell int) string {
	line := c.Name + " " + c.Type
	if pk {
		line += " PK"
	} else if c.NotNull {
		line += " NOT NULL"
	}
	expr := format.Shorten(string(c.Default), maxCell)
	switch {
	case c.Identity == "a":
		line += " GENERATED ALWAYS AS IDENTITY"
	case c.Identity == "d":
		line += " GENERATED BY DEFAULT AS IDENTITY"
	case expr == "": // no default
	case c.Generated == "s":
		line += " GENERATED ALWAYS AS (" + expr + ") STORED"
	case c.Generated == "v":
		line += " GENERATED ALWAYS AS (" + expr + ") VIRTUAL"
	default:
		line += " DEFAULT " + expr
	}
	if fk.Name != "" {
		line += " → " + qualify(schema, string(fk.RefSchema), string(fk.RefTable)) + "(" + strings.Join(fk.RefColumns, ", ") + ")"
		if a, ok := fkActions[fk.OnDelete]; ok {
			line += " ON DELETE " + a
		}
		if a, ok := fkActions[fk.OnUpdate]; ok {
			line += " ON UPDATE " + a
		}
		for _, state := range []string{" NOT VALID", " NOT ENFORCED"} { // the older rows, or all of them, can break the key
			if strings.HasSuffix(fk.Def, state) {
				line += state
			}
		}
	}
	return line + commentSuffix(c.Comment, maxCell)
}

// triggerStates names the pg_trigger.tgenabled codes of a trigger that an ordinary session does not fire.
var triggerStates = map[string]string{"D": " DISABLED", "R": " ENABLED REPLICA"}

// triggerText decodes pg_trigger.tgtype: timing, events and level. A table has no INSTEAD OF trigger.
func triggerText(typ int32) string {
	timing, level := "AFTER ", " FOR EACH STATEMENT"
	if typ&2 != 0 {
		timing = "BEFORE "
	}
	if typ&1 != 0 {
		level = " FOR EACH ROW"
	}
	var events []string
	for i, event := range []string{"INSERT", "DELETE", "UPDATE", "TRUNCATE"} {
		if typ&(4<<i) != 0 {
			events = append(events, event)
		}
	}
	return timing + strings.Join(events, " OR ") + level
}

func viewLines(d objectDetails, maxCell int) []string {
	r := d.Relation
	h := fmt.Sprintf("view %s.%s", d.Schema, d.Name)
	if r.Kind == "m" {
		h = fmt.Sprintf("materialized view %s.%s: %s, %s", d.Schema, d.Name, rowsText(r.Rows), format.Size(r.TableSize))
	}
	lines := []string{h + commentSuffix(r.Comment, maxCell)}
	for _, c := range d.Columns {
		lines = append(lines, "  "+c.Name+" "+c.Type)
	}
	lines = append(lines, "definition:")
	for _, l := range strings.Split(format.Shorten(string(r.Definition), maxCell*definitionCells), "\n") {
		lines = append(lines, "  "+l)
	}
	return lines
}

func sequenceLine(d objectDetails) string {
	s := d.Sequence
	cycle := "no cycle"
	if s.Cycle {
		cycle = "cycle"
	}
	last := "last value unknown"
	if s.LastValue != nil {
		lo, hi, of := s.Min, s.Max, ""
		if s.ColumnMax != nil && (*s.ColumnMax < hi || *s.ColumnMin > lo) {
			lo, hi, of = max(lo, *s.ColumnMin), min(hi, *s.ColumnMax), " of what its column can hold"
		}
		last = fmt.Sprintf("last value %d (%s used%s)", *s.LastValue, sequenceUsed(*s.LastValue, lo, hi, s.Increment), of)
	}
	line := fmt.Sprintf("sequence %s.%s: %s, start %d, increment %d, min %d, max %d, %s, %s",
		d.Schema, d.Name, s.DataType, s.Start, s.Increment, s.Min, s.Max, cycle, last)
	if s.OwnerTable != "" {
		line += ", owned by " + qualify(d.Schema, string(s.OwnerSchema), string(s.OwnerTable)) + "." + string(s.OwnerColumn)
	}
	return line
}

func extensionLine(d objectDetails, maxCell int) string {
	e := d.Extension
	return fmt.Sprintf("extension %s: version %s, schema %s, relocatable %s", d.Name, e.Version, e.Schema, yesNo(e.Relocatable)) +
		commentSuffix(e.Comment, maxCell)
}
