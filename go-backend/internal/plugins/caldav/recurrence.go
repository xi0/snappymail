package caldav

// The recurrence machinery of the plugin: the port of the "Recurrence helpers"
// block of plugins/caldav/index.php (lines 1330–1974) — buildNewEventIcs(),
// buildVEventDetailLines(), updateSeriesIcs(), buildOccurrenceOverrideIcs(),
// addExdateToSeries(), getVEventBlocks(), veventBlockKey() and
// mergeRecurrenceOverride().
//
// Everything here operates on the *unfolded* logical lines of an iCalendar text
// (unfoldIcs(), ical.go), and every helper returns a complete resource: the
// lines joined with CRLF plus a terminating CRLF. That trailing CRLF is part of
// the stored resource, so it is reproduced rather than normalised away.
//
// Deliberate deviations from the PHP plugin (kept small and documented):
//
//   - the merge of recurrence overrides keeps the *document order* of the
//     incoming blocks: PHP appends the blocks it did not consume in the order of
//     its $aIncomingByKey array (insertion order, a duplicate key keeps the first
//     position). A Go map would make that order random, so the keys are kept in a
//     slice as well;
//   - PHP's array_slice() keeps the untouched unfolded lines of an incoming
//     block (no rtrim()), while the base blocks are rtrim()ed. Both are
//     reproduced as they are, because the resource bytes are the contract.

import (
	"regexp"
	"strings"
)

// eventFields is the $aFields array of DoUpdateCalendarEvent(): the values the
// VEVENT detail lines are built from.
type eventFields struct {
	// Summary is "summary" ($sTitle, not trimmed).
	Summary string
	// Start is "start": the already formatted DTSTART value (Ymd\THis\Z or
	// YYYYMMDD).
	Start string
	// End is "end": the already formatted DTEND value.
	End string
	// AllDay is "allDay": selects the ";VALUE=DATE" parameters.
	AllDay bool
	// Description is "description".
	Description string
	// Location is "location".
	Location string
	// Rrule is "rrule" (trimmed by the caller).
	Rrule string
	// Exdate is "exdate": the client supplied date value list.
	Exdate string
	// Rdate is "rdate": the client supplied date value list.
	Rdate string
	// Attendees is "attendees": the participants without the organizer.
	Attendees []attendee
	// Organizer is "organizer": the {email,name} pair of the ORGANIZER line.
	Organizer attendee
}

// icsManagedProperties is the $aManaged list of updateSeriesIcs(): the properties
// the rewrite regenerates, so their stored lines are dropped from the master.
var icsManagedProperties = map[string]bool{
	"DTSTART":     true,
	"DTEND":       true,
	"SUMMARY":     true,
	"DESCRIPTION": true,
	"LOCATION":    true,
	"RRULE":       true,
	"EXDATE":      true,
	"ATTENDEE":    true,
	"ORGANIZER":   true,
}

/* ------------------------------------------------------------- assembling */

// buildNewEventIcs is CaldavPlugin::buildNewEventIcs(): a standalone
// VCALENDAR/VEVENT resource for a single event.
func buildNewEventIcs(uid string, fields eventFields) string {
	lines := []string{
		"BEGIN:VCALENDAR",
		"VERSION:2.0",
		"PRODID:-//Mailbux//CalDAV Plugin//EN",
		"BEGIN:VEVENT",
		"UID:" + uid,
		"DTSTAMP:" + icalTimestamp(),
	}

	lines = append(lines, buildVEventDetailLines(fields)...)
	lines = append(lines, "END:VEVENT", "END:VCALENDAR")

	return strings.Join(lines, "\r\n") + "\r\n"
}

// buildVEventDetailLines is CaldavPlugin::buildVEventDetailLines(): the
// DTSTART/DTEND/SUMMARY/DESCRIPTION/LOCATION/(ORGANIZER+ATTENDEE)/(RRULE|RDATE|
// EXDATE) lines of one event.
//
// DESCRIPTION and LOCATION are only written when they carry more than
// whitespace, and the RRULE value is trimmed here (the create path writes it
// untrimmed, which is why it was already trimmed by the caller).
func buildVEventDetailLines(fields eventFields) []string {
	valueParameter := ""
	if fields.AllDay {
		valueParameter = ";VALUE=DATE"
	}

	out := []string{
		"DTSTART" + valueParameter + ":" + fields.Start,
		"DTEND" + valueParameter + ":" + fields.End,
		"SUMMARY:" + escapeICSText(fields.Summary),
	}

	if "" != phpTrim(fields.Description) {
		out = append(out, "DESCRIPTION:"+escapeICSText(fields.Description))
	}
	if "" != phpTrim(fields.Location) {
		out = append(out, "LOCATION:"+escapeICSText(fields.Location))
	}
	if 0 < len(fields.Attendees) {
		out = append(out, buildAttendeeLines(fields.Attendees, fields.Organizer.Email, fields.Organizer.Name)...)
	}
	if "" != phpTrim(fields.Rrule) {
		out = append(out, "RRULE:"+phpTrim(fields.Rrule))
	}

	out = append(out, buildDatePropertyLinesArr("RDATE", fields.Rdate, fields.AllDay)...)
	out = append(out, buildDatePropertyLinesArr("EXDATE", fields.Exdate, fields.AllDay)...)

	return out
}

/* -------------------------------------------------------------- rewriting */

// updateSeriesIcs is CaldavPlugin::updateSeriesIcs(): rewrite a stored VCALENDAR
// so its *master* VEVENT matches fields, keeping recurrence overrides and
// unrelated properties intact.
//
// The master is the first VEVENT block without a RECURRENCE-ID; its managed
// properties are removed and replaced by buildVEventDetailLines(), every other
// line of the block (UID, DTSTAMP, SEQUENCE, X-…, STATUS, …) is copied as it is.
// Override blocks are copied verbatim.
func updateSeriesIcs(ics string, fields eventFields) string {
	lines := unfoldIcs(ics)
	count := len(lines)
	out := []string{}
	masterDone := false

	for index := 0; index < count; index++ {
		line := trimmedLine(lines[index])
		if "" == line {
			continue
		}

		if strings.EqualFold(line, "BEGIN:VEVENT") {
			// Locate this block and remember whether it is an override.
			override := false
			end := index
			for inner := index + 1; inner < count; inner++ {
				content := trimmedLine(lines[inner])
				if strings.EqualFold(content, "END:VEVENT") {
					end = inner
					break
				}
				if hasPrefixFold(strings.TrimLeft(content, phpTrimCutset), "RECURRENCE-ID") {
					override = true
				}
			}

			if !override && !masterDone {
				masterDone = true
				out = append(out, "BEGIN:VEVENT")

				for inner := index + 1; inner <= end; inner++ {
					content := trimmedLine(lines[inner])
					if strings.EqualFold(content, "END:VEVENT") {
						out = append(out, buildVEventDetailLines(fields)...)
						out = append(out, "END:VEVENT")
						break
					}
					// The property name without its parameters decides whether
					// the line is regenerated.
					head := content
					if position := strings.IndexByte(content, ':'); 0 <= position {
						head = content[:position]
					}
					if icsManagedProperties[strings.ToUpper(phpStrtok(head, ";"))] {
						continue
					}
					out = append(out, content)
				}

				index = end
				continue
			}

			// Non-master (override) block: copy verbatim.
			for inner := index; inner <= end; inner++ {
				out = append(out, trimmedLine(lines[inner]))
			}
			index = end
			continue
		}

		out = append(out, line)
	}

	return strings.Join(out, "\r\n") + "\r\n"
}

// buildOccurrenceOverrideIcs is CaldavPlugin::buildOccurrenceOverrideIcs(): add
// or replace a single occurrence (a RECURRENCE-ID override) inside a stored
// VCALENDAR, preserving the master and every other override.
//
// The recurrence properties of fields are cleared first: an override must not
// repeat the series RRULE/RDATE/EXDATE.
func buildOccurrenceOverrideIcs(existing, uid, recurrenceID string, fields eventFields) string {
	fields.Rrule = ""
	fields.Exdate = ""
	fields.Rdate = ""

	formatted := formatIcsDateValue(recurrenceID, fields.AllDay)

	block := []string{"BEGIN:VEVENT", "UID:" + uid}
	if "" != formatted {
		valueParameter := ""
		if fields.AllDay {
			valueParameter = ";VALUE=DATE"
		}
		block = append(block, "RECURRENCE-ID"+valueParameter+":"+formatted)
	}
	block = append(block, "DTSTAMP:"+icalTimestamp())
	block = append(block, buildVEventDetailLines(fields)...)
	block = append(block, "END:VEVENT")

	// No stored series (a brand new resource): the override is the only VEVENT.
	if "" == existing || !containsFold(existing, "BEGIN:VEVENT") {
		return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Mailbux//CalDAV Plugin//EN\r\n" +
			strings.Join(block, "\r\n") + "\r\nEND:VCALENDAR\r\n"
	}

	target := parseICalDate(recurrenceID, "")

	lines := unfoldIcs(existing)
	count := len(lines)
	out := []string{}
	inserted := false

	for index := 0; index < count; index++ {
		line := trimmedLine(lines[index])
		if "" == line {
			continue
		}

		if strings.EqualFold(line, "BEGIN:VEVENT") {
			end := index
			for inner := index + 1; inner < count; inner++ {
				if strings.EqualFold(trimmedLine(lines[inner]), "END:VEVENT") {
					end = inner
					break
				}
			}

			// Is this block the override of the edited occurrence?
			same := false
			for inner := index + 1; inner < end; inner++ {
				content := strings.TrimLeft(lines[inner], phpTrimCutset)
				if !hasPrefixFold(content, "RECURRENCE-ID") {
					continue
				}
				if position := strings.IndexByte(content, ':'); 0 <= position {
					raw := phpTrim(content[position+1:])
					if parseICalDate(raw, "") == target {
						same = true
					}
					break
				}
			}

			if same {
				out = append(out, block...)
				inserted = true
			} else {
				for inner := index; inner <= end; inner++ {
					out = append(out, trimmedLine(lines[inner]))
				}
			}

			index = end
			continue
		}

		if strings.EqualFold(line, "END:VCALENDAR") && !inserted {
			out = append(out, block...)
			inserted = true
			out = append(out, line)
			continue
		}

		out = append(out, line)
	}

	return strings.Join(out, "\r\n") + "\r\n"
}

// addExdateToSeries is CaldavPlugin::addExdateToSeries(): add an EXDATE for one
// occurrence of the master VEVENT and drop any override for that occurrence. It
// is the "delete a single occurrence" path of DoRemoveCalendarEvent().
//
// The all-day flag of the master decides the EXDATE shape (the DATE form with
// ";VALUE=DATE"), which is read back through parseICalendar().
func addExdateToSeries(ics, recurrenceID string) string {
	allDay := false
	for _, event := range parseICalendar(ics, "", "") {
		document, ok := event.(map[string]any)
		if !ok {
			continue
		}
		if "" == phpString(document["recurrenceId"]) {
			allDay = !phpEmpty(document["allDay"])
			break
		}
	}

	target := parseICalDate(recurrenceID, "")
	formatted := formatIcsDateValue(recurrenceID, allDay)

	lines := unfoldIcs(ics)
	count := len(lines)
	out := []string{}
	masterDone := false

	for index := 0; index < count; index++ {
		line := trimmedLine(lines[index])
		if "" == line {
			continue
		}

		if strings.EqualFold(line, "BEGIN:VEVENT") {
			end := index
			isOverride := false
			for inner := index + 1; inner < count; inner++ {
				content := trimmedLine(lines[inner])
				if strings.EqualFold(content, "END:VEVENT") {
					end = inner
					break
				}
				trimmed := strings.TrimLeft(content, phpTrimCutset)
				if !hasPrefixFold(trimmed, "RECURRENCE-ID") {
					continue
				}
				if position := strings.IndexByte(trimmed, ':'); 0 <= position {
					if parseICalDate(phpTrim(trimmed[position+1:]), "") == target {
						isOverride = true
					}
				}
			}

			if isOverride {
				// Drop the override of the removed occurrence.
				index = end
				continue
			}

			if !masterDone {
				masterDone = true
				for inner := index; inner <= end; inner++ {
					content := trimmedLine(lines[inner])
					if strings.EqualFold(content, "END:VEVENT") && "" != formatted {
						valueParameter := ""
						if allDay {
							valueParameter = ";VALUE=DATE"
						}
						out = append(out, "EXDATE"+valueParameter+":"+formatted)
					}
					out = append(out, content)
				}
				index = end
				continue
			}

			for inner := index; inner <= end; inner++ {
				out = append(out, trimmedLine(lines[inner]))
			}
			index = end
			continue
		}

		out = append(out, line)
	}

	return strings.Join(out, "\r\n") + "\r\n"
}

/* ------------------------------------------------------------ block merge */

// veventBlock is one VEVENT block inside an unfolded line array: the indices of
// its BEGIN:VEVENT and END:VEVENT lines (the latter is the index of the END line,
// or the last line of the document when the block is not terminated).
type veventBlock struct {
	// start is the index of BEGIN:VEVENT.
	start int
	// end is the index of END:VEVENT.
	end int
}

// getVEventBlocks is CaldavPlugin::getVEventBlocks(): the indexed VEVENT blocks
// of an unfolded line array.
func getVEventBlocks(lines []string) []veventBlock {
	blocks := []veventBlock{}
	count := len(lines)

	for index := 0; index < count; index++ {
		if !strings.EqualFold(trimmedLine(lines[index]), "BEGIN:VEVENT") {
			continue
		}

		inner := index + 1
		for inner < count && !strings.EqualFold(trimmedLine(lines[inner]), "END:VEVENT") {
			inner++
		}

		// min($j, $iCount - 1): an unterminated block ends with the document.
		end := inner
		if count-1 < end {
			end = count - 1
		}

		blocks = append(blocks, veventBlock{start: index, end: end})
		index = inner
	}

	return blocks
}

// veventBlockKey is CaldavPlugin::veventBlockKey(): the "UID|RECURRENCE-ID" key
// that identifies a recurrence override, or "" when the block is not one.
func veventBlockKey(lines []string, block veventBlock) string {
	uid := ""
	recurrence := ""

	for index := block.start; index <= block.end && index < len(lines); index++ {
		line := strings.TrimLeft(lines[index], phpTrimCutset)

		position := strings.IndexByte(line, ':')
		if 0 > position {
			continue
		}

		value := phpTrim(line[position+1:])

		switch strings.ToUpper(phpStrtok(line[:position], ";")) {
		case "UID":
			uid = value
		case "RECURRENCE-ID":
			recurrence = parseICalDate(value, "")
		}
	}

	if "" == recurrence {
		return ""
	}
	return uid + "|" + recurrence
}

// incomingOverride is one recurrence override block of the incoming resource,
// kept in document order so the emitted resource is deterministic.
type incomingOverride struct {
	// key is the veventBlockKey() of the block.
	key string
	// lines are the untouched unfolded lines of the block.
	lines []string
}

// mergeRecurrenceOverride is CaldavPlugin::mergeRecurrenceOverride(): merge the
// recurrence-override VEVENTs of an incoming resource into a stored one.
//
// It is used when a received invite updates or cancels a single occurrence of a
// recurring event: the master of the stored resource must stay (it carries the
// RRULE), only the targeted override is replaced or added.
//
// A source without any override block is returned unchanged, exactly like PHP.
func mergeRecurrenceOverride(base, incoming string) string {
	baseLines := unfoldIcs(base)
	incomingLines := unfoldIcs(incoming)
	baseBlocks := getVEventBlocks(baseLines)

	overrides := []incomingOverride{}
	byKey := map[string]int{}

	for _, block := range getVEventBlocks(incomingLines) {
		key := veventBlockKey(incomingLines, block)
		if "" == key {
			continue
		}

		end := block.end + 1
		if len(incomingLines) < end {
			end = len(incomingLines)
		}
		lines := incomingLines[block.start:end]

		// A duplicate key replaces the value but keeps its position, like a PHP
		// associative array assignment.
		if position, exists := byKey[key]; exists {
			overrides[position].lines = lines
			continue
		}
		byKey[key] = len(overrides)
		overrides = append(overrides, incomingOverride{key: key, lines: lines})
	}

	if 0 == len(overrides) {
		return incoming
	}

	out := []string{}
	count := len(baseLines)
	blockIndex := 0
	emitted := map[string]bool{}

	for index := 0; index < count; index++ {
		line := trimmedLine(baseLines[index])

		if blockIndex < len(baseBlocks) && index == baseBlocks[blockIndex].start {
			block := baseBlocks[blockIndex]
			key := veventBlockKey(baseLines, block)

			position, replaced := byKey[key]
			if "" != key && replaced {
				out = append(out, overrides[position].lines...)
				emitted[key] = true
			} else {
				for inner := block.start; inner <= block.end && inner < count; inner++ {
					out = append(out, trimmedLine(baseLines[inner]))
				}
			}

			index = block.end
			blockIndex++
			continue
		}

		if strings.EqualFold(line, "END:VCALENDAR") {
			// Overrides the base resource did not have yet are appended last, in
			// the document order of the incoming resource.
			for _, override := range overrides {
				if emitted[override.key] {
					continue
				}
				out = append(out, override.lines...)
			}
			out = append(out, line)
			continue
		}

		out = append(out, line)
	}

	return strings.Join(out, "\r\n") + "\r\n"
}

/* ------------------------------------------------------------------ dates */

// updateDatePrefixPattern is the '/^(\d{4}-\d{2}-\d{2})/' match of
// DoUpdateCalendarEvent(): the update path extracts the date part of an
// all-day value, unlike the create path (which only removes the dashes).
var updateDatePrefixPattern = regexp.MustCompile(`^([0-9]{4}-[0-9]{2}-[0-9]{2})`)

// updateEventDateValues is the "Format dates" block of
// DoUpdateCalendarEvent(): the DTSTART/DTEND values of an update request.
//
// An all-day value keeps its date as it was sent (the date part is extracted
// from an ISO string, so the day does not shift for a user east of UTC); a timed
// value is parsed as the ISO string the frontend sends and converted to UTC.
func updateEventDateValues(start, end string, allDay bool) (string, string, error) {
	if allDay {
		startDate := start
		if match := updateDatePrefixPattern.FindStringSubmatch(start); nil != match {
			startDate = match[1]
		}
		endDate := end
		if match := updateDatePrefixPattern.FindStringSubmatch(end); nil != match {
			endDate = match[1]
		}
		return strings.ReplaceAll(startDate, "-", ""), strings.ReplaceAll(endDate, "-", ""), nil
	}

	dtStart, err := icalDateTime(start)
	if nil != err {
		return "", "", err
	}
	dtEnd, err := icalDateTime(end)
	if nil != err {
		return "", "", err
	}

	return icalICSDate(dtStart), icalICSDate(dtEnd), nil
}
