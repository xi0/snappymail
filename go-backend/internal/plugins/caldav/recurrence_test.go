package caldav

// The step 31 acceptance checks: the recurrence machinery (updateSeriesIcs,
// buildOccurrenceOverrideIcs, addExdateToSeries, getVEventBlocks,
// veventBlockKey, mergeRecurrenceOverride) and the two actions built on it —
// DoUpdateCalendarEvent (series vs occurrence, fetching the current resource
// first) and DoDeleteCalendarEvent — against the mock CalDAV server.

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// seriesIcs is a stored recurring resource: a master VEVENT with RRULE and
// EXDATE, a VTIMEZONE that the rewrite must not touch, one property the plugin
// does not understand and one RECURRENCE-ID override.
var seriesIcs = []string{
	"BEGIN:VCALENDAR",
	"VERSION:2.0",
	"PRODID:-//Mailbux//CalDAV Plugin//EN",
	"BEGIN:VTIMEZONE",
	"TZID:Europe/Berlin",
	"END:VTIMEZONE",
	"BEGIN:VEVENT",
	"UID:series-1",
	"DTSTAMP:20251101T100000Z",
	"DTSTART:20251106T143000Z",
	"DTEND:20251106T153000Z",
	"SUMMARY:Standup",
	"DESCRIPTION:Old",
	"SEQUENCE:2",
	"X-CUSTOM:keep",
	"RRULE:FREQ=WEEKLY",
	"EXDATE:20251113T143000Z",
	"END:VEVENT",
	"BEGIN:VEVENT",
	"UID:series-1",
	"RECURRENCE-ID:20251120T143000Z",
	"DTSTAMP:20251101T100000Z",
	"DTSTART:20251120T160000Z",
	"DTEND:20251120T170000Z",
	"SUMMARY:Moved standup",
	"END:VEVENT",
	"END:VCALENDAR",
}

// icsText joins lines the way a stored resource is written (CRLF, terminated).
func icsText(lines []string) string { return strings.Join(lines, "\r\n") + "\r\n" }

// icsLines splits a resource back into its lines (without the empty tail).
func icsLines(text string) []string {
	lines := strings.Split(text, "\r\n")
	if 0 < len(lines) && "" == lines[len(lines)-1] {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// maskDTSTAMP replaces the generated DTSTAMP values so a body can be compared.
func maskDTSTAMP(text string) string {
	lines := icsLines(text)
	for index, line := range lines {
		if strings.HasPrefix(line, "DTSTAMP:") {
			lines[index] = "DTSTAMP:<now>"
		}
	}
	return icsText(lines)
}

func TestInitRegistersTheStep31Surface(t *testing.T) {
	f := newFixture(t, nil)

	for _, action := range []string{"UpdateCalendarEvent", "DeleteCalendarEvent"} {
		if !f.manager.HasAdditionalJSON("DoPlugin" + action) {
			t.Errorf("DoPlugin%s must be registered", action)
		}
	}
}

/* --------------------------------------------------------------- helpers */

func TestBuildVEventDetailLines(t *testing.T) {
	// A full field set: the organizer is emitted as ORGANIZER (with a quoted CN),
	// the attendees follow, and the description/location are escaped as TEXT.
	lines := buildVEventDetailLines(eventFields{
		Summary:     "Standup, daily; sync",
		Start:       "20251106T143000Z",
		End:         "20251106T153000Z",
		Description: "Line 1\nLine 2",
		Location:    "Room 1, HQ",
		Rrule:       " FREQ=WEEKLY ",
		Exdate:      "20251113",
		Rdate:       "20251120T143000Z",
		Attendees:   []attendee{{Email: "jane@example.com", Name: "Jane Doe", Partstat: "accepted"}},
		Organizer:   attendee{Email: "user@example.com", Name: "User Name"},
	})

	want := []string{
		"DTSTART:20251106T143000Z",
		"DTEND:20251106T153000Z",
		`SUMMARY:Standup\, daily\; sync`,
		`DESCRIPTION:Line 1\nLine 2`,
		`LOCATION:Room 1\, HQ`,
		`ORGANIZER;CN="User Name":mailto:user@example.com`,
		`ATTENDEE;CUTYPE=INDIVIDUAL;ROLE=REQ-PARTICIPANT;PARTSTAT=ACCEPTED;RSVP=TRUE;CN="Jane Doe":mailto:jane@example.com`,
		"RRULE:FREQ=WEEKLY",
		"RDATE:20251120T143000Z",
		"EXDATE:20251113T000000Z",
	}

	if strings.Join(want, "\n") != strings.Join(lines, "\n") {
		t.Errorf("detail lines =\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}

	// An all-day event uses the DATE form, and empty optional values are omitted
	// (whitespace only counts as empty).
	allDay := buildVEventDetailLines(eventFields{
		Summary:     "Holiday",
		Start:       "20251106",
		End:         "20251107",
		AllDay:      true,
		Description: "  ",
		Location:    "",
	})

	wantAllDay := []string{
		"DTSTART;VALUE=DATE:20251106",
		"DTEND;VALUE=DATE:20251107",
		"SUMMARY:Holiday",
	}
	if strings.Join(wantAllDay, "\n") != strings.Join(allDay, "\n") {
		t.Errorf("all-day detail lines =\n%s\nwant\n%s", strings.Join(allDay, "\n"), strings.Join(wantAllDay, "\n"))
	}
}

func TestBuildNewEventIcs(t *testing.T) {
	body := maskDTSTAMP(buildNewEventIcs("event-1@example.com", eventFields{
		Summary: "Standup",
		Start:   "20251106T143000Z",
		End:     "20251106T153000Z",
	}))

	want := icsText([]string{
		"BEGIN:VCALENDAR",
		"VERSION:2.0",
		"PRODID:-//Mailbux//CalDAV Plugin//EN",
		"BEGIN:VEVENT",
		"UID:event-1@example.com",
		"DTSTAMP:<now>",
		"DTSTART:20251106T143000Z",
		"DTEND:20251106T153000Z",
		"SUMMARY:Standup",
		"END:VEVENT",
		"END:VCALENDAR",
	})

	if want != body {
		t.Errorf("buildNewEventIcs() =\n%q\nwant\n%q", body, want)
	}
}

func TestUpdateEventDateValues(t *testing.T) {
	// The update path extracts the date part of an all-day value (the create path
	// only strips the dashes), so an ISO string does not shift the day.
	start, end, err := updateEventDateValues("2025-11-06T14:30:00.000Z", "2025-11-07T00:00:00.000Z", true)
	if nil != err {
		t.Fatalf("updateEventDateValues(allDay): %v", err)
	}
	if "20251106" != start || "20251107" != end {
		t.Errorf("all-day values = %q/%q, want 20251106/20251107", start, end)
	}

	// A date-only value is used as it is.
	if start, _, _ = updateEventDateValues("2025-11-06", "2025-11-07", true); "20251106" != start {
		t.Errorf("date-only value = %q", start)
	}

	// A timed value is converted to UTC.
	start, end, err = updateEventDateValues("2025-11-06T14:30:00.000Z", "2025-11-06T15:30:00.000Z", false)
	if nil != err {
		t.Fatalf("updateEventDateValues(timed): %v", err)
	}
	if "20251106T143000Z" != start || "20251106T153000Z" != end {
		t.Errorf("timed values = %q/%q", start, end)
	}

	// A malformed value is reported instead of guessed.
	if _, _, err := updateEventDateValues("not a date", "2025-11-06", false); nil == err {
		t.Error("updateEventDateValues() must reject an unparsable value")
	}
}

func TestUpdateSeriesIcs(t *testing.T) {
	body := updateSeriesIcs(icsText(seriesIcs), eventFields{
		Summary:     "Daily",
		Start:       "20251201T140000Z",
		End:         "20251201T150000Z",
		Description: "New",
		Exdate:      "20251113T143000Z,20251127T143000Z",
	})

	want := icsText([]string{
		"BEGIN:VCALENDAR",
		"VERSION:2.0",
		"PRODID:-//Mailbux//CalDAV Plugin//EN",
		// The VTIMEZONE is untouched.
		"BEGIN:VTIMEZONE",
		"TZID:Europe/Berlin",
		"END:VTIMEZONE",
		// The master keeps UID, DTSTAMP, SEQUENCE and unknown properties, and gets
		// the regenerated detail lines (including the re-supplied EXDATEs).
		"BEGIN:VEVENT",
		"UID:series-1",
		"DTSTAMP:20251101T100000Z",
		"SEQUENCE:2",
		"X-CUSTOM:keep",
		"DTSTART:20251201T140000Z",
		"DTEND:20251201T150000Z",
		"SUMMARY:Daily",
		"DESCRIPTION:New",
		"EXDATE:20251113T143000Z",
		"EXDATE:20251127T143000Z",
		"END:VEVENT",
		// The recurrence override is copied verbatim.
		"BEGIN:VEVENT",
		"UID:series-1",
		"RECURRENCE-ID:20251120T143000Z",
		"DTSTAMP:20251101T100000Z",
		"DTSTART:20251120T160000Z",
		"DTEND:20251120T170000Z",
		"SUMMARY:Moved standup",
		"END:VEVENT",
		"END:VCALENDAR",
	})

	if want != body {
		t.Errorf("updateSeriesIcs() =\n%q\nwant\n%q", body, want)
	}
}

func TestUpdateSeriesIcsSkipsAnOverrideAsMaster(t *testing.T) {
	// A resource whose first VEVENT is an override: PHP only rewrites the first
	// block without a RECURRENCE-ID, so both blocks stay untouched here.
	override := icsText([]string{
		"BEGIN:VCALENDAR",
		"BEGIN:VEVENT",
		"UID:x",
		"RECURRENCE-ID:20251120T143000Z",
		"SUMMARY:Override",
		"END:VEVENT",
		"END:VCALENDAR",
	})

	body := updateSeriesIcs(override, eventFields{Summary: "New", Start: "20251201T140000Z", End: "20251201T150000Z"})

	if strings.Contains(body, "SUMMARY:New") {
		t.Errorf("updateSeriesIcs() rewrote an override block: %q", body)
	}
	if !strings.Contains(body, "SUMMARY:Override") {
		t.Errorf("updateSeriesIcs() lost the override: %q", body)
	}
}

func TestBuildOccurrenceOverrideIcsAppendsToTheSeries(t *testing.T) {
	body := maskDTSTAMP(buildOccurrenceOverrideIcs(icsText(seriesIcs), "series-1", "20251127T143000Z", eventFields{
		Summary: "Moved again",
		Start:   "20251127T160000Z",
		End:     "20251127T170000Z",
		// The recurrence properties must not be repeated on an override.
		Rrule:  "FREQ=WEEKLY",
		Exdate: "20251113T143000Z",
	}))

	// The new override is appended before END:VCALENDAR; master and the existing
	// override are untouched.
	want := maskDTSTAMP(icsText(append(append([]string{}, seriesIcs[:len(seriesIcs)-1]...),
		"BEGIN:VEVENT",
		"UID:series-1",
		"RECURRENCE-ID:20251127T143000Z",
		"DTSTAMP:20251101T100000Z",
		"DTSTART:20251127T160000Z",
		"DTEND:20251127T170000Z",
		"SUMMARY:Moved again",
		"END:VEVENT",
		"END:VCALENDAR",
	)))

	if want != body {
		t.Errorf("buildOccurrenceOverrideIcs() =\n%q\nwant\n%q", body, want)
	}
}

func TestBuildOccurrenceOverrideIcsReplacesAnOverride(t *testing.T) {
	body := maskDTSTAMP(buildOccurrenceOverrideIcs(icsText(seriesIcs), "series-1", "20251120T143000Z", eventFields{
		Summary: "Moved standup",
		Start:   "20251120T170000Z",
		End:     "20251120T180000Z",
	}))

	want := maskDTSTAMP(icsText(append(append([]string{}, seriesIcs[:18]...),
		"BEGIN:VEVENT",
		"UID:series-1",
		"RECURRENCE-ID:20251120T143000Z",
		"DTSTAMP:20251101T100000Z",
		"DTSTART:20251120T170000Z",
		"DTEND:20251120T180000Z",
		"SUMMARY:Moved standup",
		"END:VEVENT",
		"END:VCALENDAR",
	)))

	if want != body {
		t.Errorf("buildOccurrenceOverrideIcs() =\n%q\nwant\n%q", body, want)
	}
}

func TestBuildOccurrenceOverrideIcsWithoutAResource(t *testing.T) {
	// No stored series: the override is the only VEVENT of a fresh resource.
	body := maskDTSTAMP(buildOccurrenceOverrideIcs("", "series-1", "20251127", eventFields{
		Summary: "Holiday occurrence",
		Start:   "20251127",
		End:     "20251128",
		AllDay:  true,
	}))

	want := icsText([]string{
		"BEGIN:VCALENDAR",
		"VERSION:2.0",
		"PRODID:-//Mailbux//CalDAV Plugin//EN",
		"BEGIN:VEVENT",
		"UID:series-1",
		"RECURRENCE-ID;VALUE=DATE:20251127",
		"DTSTAMP:<now>",
		"DTSTART;VALUE=DATE:20251127",
		"DTEND;VALUE=DATE:20251128",
		"SUMMARY:Holiday occurrence",
		"END:VEVENT",
		"END:VCALENDAR",
	})

	if want != body {
		t.Errorf("buildOccurrenceOverrideIcs() =\n%q\nwant\n%q", body, want)
	}
}

func TestAddExdateToSeries(t *testing.T) {
	body := addExdateToSeries(icsText(seriesIcs), "20251127T143000Z")

	// The EXDATE is inserted into the master right before its END:VEVENT (the
	// EXDATE of the series is kept), and the unrelated override is untouched.
	want := icsText(append(append([]string{}, seriesIcs[:17]...),
		"EXDATE:20251127T143000Z",
		"END:VEVENT",
		"BEGIN:VEVENT",
		"UID:series-1",
		"RECURRENCE-ID:20251120T143000Z",
		"DTSTAMP:20251101T100000Z",
		"DTSTART:20251120T160000Z",
		"DTEND:20251120T170000Z",
		"SUMMARY:Moved standup",
		"END:VEVENT",
		"END:VCALENDAR",
	))

	if want != body {
		t.Errorf("addExdateToSeries() =\n%q\nwant\n%q", body, want)
	}
}

func TestAddExdateToSeriesDropsTheOverride(t *testing.T) {
	// Removing the occurrence that has an override: the override disappears and
	// only the master is excluded.
	body := addExdateToSeries(icsText(seriesIcs), "20251120T143000Z")

	if strings.Contains(body, "RECURRENCE-ID") {
		t.Errorf("addExdateToSeries() kept the override: %q", body)
	}
	if 1 != strings.Count(body, "EXDATE:20251120T143000Z") {
		t.Errorf("addExdateToSeries() =\n%q", body)
	}
}

func TestAddExdateToSeriesKeepsTheAllDayForm(t *testing.T) {
	allDay := icsText([]string{
		"BEGIN:VCALENDAR",
		"BEGIN:VEVENT",
		"UID:x",
		"DTSTART;VALUE=DATE:20251106",
		"DTEND;VALUE=DATE:20251107",
		"SUMMARY:Holiday",
		"END:VEVENT",
		"END:VCALENDAR",
	})

	body := addExdateToSeries(allDay, "20251113")

	if !strings.Contains(body, "EXDATE;VALUE=DATE:20251113") {
		t.Errorf("addExdateToSeries() = %q, want the DATE form", body)
	}
}

func TestGetVEventBlocksAndKey(t *testing.T) {
	lines := unfoldIcs(icsText(seriesIcs))
	blocks := getVEventBlocks(lines)

	if 2 != len(blocks) {
		t.Fatalf("getVEventBlocks() = %#v, want two blocks", blocks)
	}
	if 6 != blocks[0].start || 17 != blocks[0].end {
		t.Errorf("blocks[0] = %#v, want 6..17", blocks[0])
	}
	if 18 != blocks[1].start || 25 != blocks[1].end {
		t.Errorf("blocks[1] = %#v, want 18..25", blocks[1])
	}

	// Only a block with a RECURRENCE-ID has a key, and the value is normalised.
	if key := veventBlockKey(lines, blocks[0]); "" != key {
		t.Errorf("master key = %q, want the empty string", key)
	}
	if key := veventBlockKey(lines, blocks[1]); "series-1|2025-11-20T14:30:00Z" != key {
		t.Errorf("override key = %q", key)
	}

	// An unterminated block ends with the document.
	if blocks := getVEventBlocks(unfoldIcs("BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:x\r\n")); 1 != len(blocks) || 3 != blocks[0].end {
		t.Errorf("unterminated block = %#v", blocks)
	}
}

func TestMergeRecurrenceOverride(t *testing.T) {
	incoming := icsText([]string{
		"BEGIN:VCALENDAR",
		"VERSION:2.0",
		"METHOD:REQUEST",
		"BEGIN:VEVENT",
		"UID:series-1",
		"RECURRENCE-ID:20251127T143000Z",
		"SUMMARY:New occurrence",
		"END:VEVENT",
		"END:VCALENDAR",
	})

	body := mergeRecurrenceOverride(icsText(seriesIcs), incoming)

	// The trailing "" element of the unfolded base resource is emitted as an empty
	// line, exactly like the PHP loop does, hence the extra CRLF at the end.
	want := icsText(append(append([]string{}, seriesIcs[:len(seriesIcs)-1]...),
		"BEGIN:VEVENT",
		"UID:series-1",
		"RECURRENCE-ID:20251127T143000Z",
		"SUMMARY:New occurrence",
		"END:VEVENT",
		"END:VCALENDAR",
		"",
	))

	if want != body {
		t.Errorf("mergeRecurrenceOverride() =\n%q\nwant\n%q", body, want)
	}

	// The same override in the incoming resource replaces the stored one.
	replacing := icsText([]string{
		"BEGIN:VCALENDAR",
		"BEGIN:VEVENT",
		"UID:series-1",
		"RECURRENCE-ID:20251120T143000Z",
		"SUMMARY:Moved again",
		"END:VEVENT",
		"END:VCALENDAR",
	})

	body = mergeRecurrenceOverride(icsText(seriesIcs), replacing)
	if 1 != strings.Count(body, "RECURRENCE-ID:20251120T143000Z") {
		t.Errorf("mergeRecurrenceOverride() = %q, want a single override", body)
	}
	if !strings.Contains(body, "SUMMARY:Moved again") || strings.Contains(body, "SUMMARY:Moved standup") {
		t.Errorf("mergeRecurrenceOverride() did not replace the override: %q", body)
	}
	// The master (with its RRULE) survives.
	if !strings.Contains(body, "RRULE:FREQ=WEEKLY") {
		t.Errorf("mergeRecurrenceOverride() lost the master: %q", body)
	}

	// An incoming resource without any override is returned unchanged.
	plain := icsText([]string{"BEGIN:VCALENDAR", "BEGIN:VEVENT", "UID:x", "END:VEVENT", "END:VCALENDAR"})
	if plain != mergeRecurrenceOverride(icsText(seriesIcs), plain) {
		t.Error("mergeRecurrenceOverride() must return an incoming resource without overrides unchanged")
	}
}

func TestUpdatedSeriesRoundTripsThroughTheParser(t *testing.T) {
	// The rewritten resource must still be readable as the same series: the master
	// carries the new details plus the exclusions, and the override keeps its
	// RECURRENCE-ID.
	body := updateSeriesIcs(icsText(seriesIcs), eventFields{
		Summary: "Daily",
		Start:   "20251201T140000Z",
		End:     "20251201T150000Z",
		Exdate:  "20251113T143000Z",
	})

	events := parseICalendar(body, "/e.ics", `"1"`)
	if 2 != len(events) {
		t.Fatalf("parseICalendar() = %d events, want the master and the override", len(events))
	}

	master, _ := events[0].(map[string]any)
	if "" != phpString(master["recurrenceId"]) {
		t.Errorf("events[0].recurrenceId = %v, want the master", master["recurrenceId"])
	}
	if "Daily" != master["summary"] || "2025-12-01T14:00:00Z" != master["dtstart"] {
		t.Errorf("master = %#v", master)
	}
	if exdate, _ := master["exdate"].([]any); 1 != len(exdate) || "2025-11-13T14:30:00Z" != exdate[0] {
		t.Errorf("master.exdate = %#v", master["exdate"])
	}
	if "/e.ics" != master["href"] || `"1"` != master["etag"] {
		t.Errorf("master href/etag = %v/%v", master["href"], master["etag"])
	}

	override, _ := events[1].(map[string]any)
	if "2025-11-20T14:30:00Z" != override["recurrenceId"] || "Moved standup" != override["summary"] {
		t.Errorf("override = %#v", override)
	}

	// The single-occurrence override of the update path parses back the same way.
	single := parseICalendar(buildOccurrenceOverrideIcs("", "series-1", "20251127", eventFields{
		Summary: "Holiday occurrence",
		Start:   "20251127",
		End:     "20251128",
		AllDay:  true,
	}), "/e.ics", "")

	if 1 != len(single) {
		t.Fatalf("parseICalendar(override) = %d events, want 1", len(single))
	}
	document, _ := single[0].(map[string]any)
	if "2025-11-27" != document["recurrenceId"] || true != document["allDay"] {
		t.Errorf("override event = %#v", document)
	}
}

/* --------------------------------------------------------------- actions */

// updateEventFixture answers the GET of the stored resource with existing (nil
// makes the GET 404) and the PUT with status.
func updateEventFixture(t *testing.T, existing *string, status int) (*fixture, *calDAVServer) {
	t.Helper()

	mock := newCalDAVServer(t)
	mock.handler = func(w http.ResponseWriter, r *http.Request, _ string) {
		switch r.Method {
		case http.MethodGet:
			if nil == existing {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, *existing)
		case http.MethodPut:
			w.WriteHeader(status)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}

	f := newDiscoveryFixture(t, mock)
	f.main.SetName("User Name")

	return f, mock
}

func TestUpdateCalendarEventSeries(t *testing.T) {
	existing := icsText(seriesIcs)
	f, mock := updateEventFixture(t, &existing, http.StatusNoContent)

	document := runPluginAction(t, f, actionParams(f, map[string]any{
		"EventId":     "series-1",
		"CalendarId":  "personal",
		"Title":       "Daily",
		"Start":       "2025-12-01T14:00:00.000Z",
		"End":         "2025-12-01T15:00:00.000Z",
		"Description": "New",
		"Exdate":      "20251113T143000Z",
		"Attendees": []any{
			map[string]any{"email": "jane@example.com", "name": "Jane Doe"},
		},
	}), "UpdateCalendarEvent")

	if true != document["success"] {
		t.Fatalf("UpdateCalendarEvent = %#v", document)
	}

	if 2 != len(mock.requests) {
		t.Fatalf("the plugin made %d requests, want the GET and the PUT", len(mock.requests))
	}

	wantURL := "/dav/cal/user@example.com/personal/series-1.ics"
	if get := mock.requests[0]; "GET" != get.method || wantURL != get.uri {
		t.Errorf("first request = %s %q, want GET %q", get.method, get.uri, wantURL)
	}
	if "" != mock.requests[0].body {
		t.Errorf("GET body = %q, want none", mock.requests[0].body)
	}

	put := mock.requests[1]
	if "PUT" != put.method || wantURL != put.uri {
		t.Errorf("second request = %s %q, want PUT %q", put.method, put.uri, wantURL)
	}
	if "text/calendar; charset=utf-8" != put.header.Get("Content-Type") {
		t.Errorf("Content-Type = %q", put.header.Get("Content-Type"))
	}
	// No Depth header: the PUT must not inherit the PROPFIND default.
	if value := put.header.Get("Depth"); "" != value {
		t.Errorf("Depth = %q, want none", value)
	}

	// The master was rewritten in place: the RRULE/EXDATE are regenerated from the
	// request, UID/SEQUENCE/X-CUSTOM survive, and the override block is kept.
	body := put.body
	for _, fragment := range []string{
		"UID:series-1\r\nDTSTAMP:20251101T100000Z\r\nSEQUENCE:2\r\nX-CUSTOM:keep\r\n",
		"DTSTART:20251201T140000Z\r\nDTEND:20251201T150000Z\r\n",
		"SUMMARY:Daily\r\nDESCRIPTION:New\r\n",
		"EXDATE:20251113T143000Z\r\nEND:VEVENT",
		"RECURRENCE-ID:20251120T143000Z",
		`ORGANIZER;CN="User Name":mailto:user@example.com`,
		`ATTENDEE;CUTYPE=INDIVIDUAL;ROLE=REQ-PARTICIPANT;PARTSTAT=NEEDS-ACTION;RSVP=TRUE;CN="Jane Doe":mailto:jane@example.com`,
	} {
		if !strings.Contains(body, fragment) {
			t.Errorf("PUT body is missing %q:\n%s", fragment, body)
		}
	}
	if 2 != strings.Count(body, "BEGIN:VEVENT") {
		t.Errorf("PUT body has %d VEVENTs, want the master and the one override:\n%s",
			strings.Count(body, "BEGIN:VEVENT"), body)
	}
}

func TestUpdateCalendarEventOccurrence(t *testing.T) {
	existing := icsText(seriesIcs)
	f, mock := updateEventFixture(t, &existing, http.StatusCreated)

	document := runPluginAction(t, f, actionParams(f, map[string]any{
		"EventId":      "series-1",
		"CalendarId":   "personal",
		"Title":        "Moved again",
		"Start":        "2025-11-27T16:00:00.000Z",
		"End":          "2025-11-27T17:00:00.000Z",
		"Mode":         " OCCURRENCE ",
		"RecurrenceId": "20251127T143000Z",
	}), "UpdateCalendarEvent")

	if true != document["success"] {
		t.Fatalf("UpdateCalendarEvent = %#v", document)
	}

	body := maskDTSTAMP(mock.requests[1].body)
	want := maskDTSTAMP(icsText(append(append([]string{}, seriesIcs[:len(seriesIcs)-1]...),
		"BEGIN:VEVENT",
		"UID:series-1",
		"RECURRENCE-ID:20251127T143000Z",
		"DTSTAMP:20251101T100000Z",
		"DTSTART:20251127T160000Z",
		"DTEND:20251127T170000Z",
		"SUMMARY:Moved again",
		"END:VEVENT",
		"END:VCALENDAR",
	)))

	if want != body {
		t.Errorf("PUT body =\n%q\nwant\n%q", body, want)
	}
}

func TestUpdateCalendarEventWithoutAStoredResource(t *testing.T) {
	// The GET answers 404, so a fresh resource is built from the request.
	f, mock := updateEventFixture(t, nil, http.StatusCreated)

	document := runPluginAction(t, f, actionParams(f, map[string]any{
		"EventId":    "event-2",
		"CalendarId": "personal",
		"Title":      "Holiday",
		"Start":      "2025-11-06",
		"End":        "2025-11-07",
		"AllDay":     1,
	}), "UpdateCalendarEvent")

	if true != document["success"] {
		t.Fatalf("UpdateCalendarEvent = %#v", document)
	}

	body := maskDTSTAMP(mock.requests[1].body)
	want := icsText([]string{
		"BEGIN:VCALENDAR",
		"VERSION:2.0",
		"PRODID:-//Mailbux//CalDAV Plugin//EN",
		"BEGIN:VEVENT",
		"UID:event-2",
		"DTSTAMP:<now>",
		"DTSTART;VALUE=DATE:20251106",
		"DTEND;VALUE=DATE:20251107",
		"SUMMARY:Holiday",
		"END:VEVENT",
		"END:VCALENDAR",
	})

	if want != body {
		t.Errorf("PUT body =\n%q\nwant\n%q", body, want)
	}
}

func TestUpdateCalendarEventUsesTheServerReportedURL(t *testing.T) {
	existing := icsText(seriesIcs)
	f, mock := updateEventFixture(t, &existing, http.StatusNoContent)

	runPluginAction(t, f, actionParams(f, map[string]any{
		"EventId":    "series-1",
		"CalendarId": "personal",
		"Title":      "Standup",
		"Start":      "2025-11-06T14:30:00.000Z",
		"End":        "2025-11-06T15:30:00.000Z",
		"EventUrl":   mock.calendarHome() + "/personal/series-1.ics",
	}), "UpdateCalendarEvent")

	// The href reported by the REPORT is used unchanged for both requests.
	for _, request := range mock.requests {
		if want := "/dav/cal/user@example.com/personal/series-1.ics"; want != request.uri {
			t.Errorf("%s uri = %q, want %q", request.method, request.uri, want)
		}
	}
}

func TestUpdateCalendarEventRequiresIDAndTitle(t *testing.T) {
	f, mock := updateEventFixture(t, nil, http.StatusNoContent)

	cases := []map[string]any{
		{"EventId": "", "Title": "Standup"},
		{"EventId": "event-1", "Title": ""},
		// PHP: !$sTitle — the string "0" is empty as well.
		{"EventId": "event-1", "Title": "0"},
	}

	for _, params := range cases {
		params["Start"] = "2025-11-06T14:30:00.000Z"
		params["End"] = "2025-11-06T15:30:00.000Z"

		document := runPluginAction(t, f, actionParams(f, params), "UpdateCalendarEvent")

		if false != document["success"] {
			t.Errorf("UpdateCalendarEvent(%v) = %#v, want a failure", params, document)
		}
		if "Event ID and title required" != document["error"] {
			t.Errorf("error = %v", document["error"])
		}
	}

	if 0 != len(mock.requests) {
		t.Errorf("an invalid request must not reach the server: %#v", mock.requests)
	}
}

func TestUpdateCalendarEventReportsTheHTTPStatus(t *testing.T) {
	existing := icsText(seriesIcs)
	f, _ := updateEventFixture(t, &existing, http.StatusForbidden)

	document := runPluginAction(t, f, actionParams(f, map[string]any{
		"EventId": "series-1",
		"Title":   "Standup",
		"Start":   "2025-11-06T14:30:00.000Z",
		"End":     "2025-11-06T15:30:00.000Z",
	}), "UpdateCalendarEvent")

	if false != document["success"] {
		t.Errorf("success = %v, want false", document["success"])
	}
	if "CalDAV error: 403" != document["error"] {
		t.Errorf("error = %v", document["error"])
	}
}

func TestUpdateCalendarEventWithoutAnAccount(t *testing.T) {
	mock := newCalDAVServer(t)
	f := newDiscoveryFixture(t, mock)

	guest := &testActions{params: map[string]any{"EventId": "x", "Title": "y"}, main: f.main, env: f.env}

	document := runPluginAction(t, f, guest, "UpdateCalendarEvent")

	if "Please log in first" != document["error"] {
		t.Errorf("error = %v", document["error"])
	}
	if 0 != len(mock.requests) {
		t.Errorf("a guest must not reach the CalDAV server: %#v", mock.requests)
	}
}

func TestDeleteCalendarEvent(t *testing.T) {
	cases := []struct {
		status  int
		success any
	}{
		{http.StatusNoContent, true},
		{http.StatusOK, true},
		// Unlike a calendar collection, a 404 is a failure for an event.
		{http.StatusNotFound, false},
		{http.StatusForbidden, false},
	}

	for _, test := range cases {
		mock := newCalDAVServer(t)
		status := test.status
		mock.handler = func(w http.ResponseWriter, _ *http.Request, _ string) {
			w.WriteHeader(status)
		}

		f := newDiscoveryFixture(t, mock)

		document := runPluginAction(t, f, actionParams(f, map[string]any{
			"EventId":    "series-1",
			"CalendarId": "personal",
		}), "DeleteCalendarEvent")

		if test.success != document["success"] {
			t.Errorf("DELETE %d: success = %v, want %v (%v)", status, document["success"], test.success, document["error"])
		}

		if 1 != len(mock.requests) {
			t.Fatalf("DELETE %d: the plugin made %d requests, want 1", status, len(mock.requests))
		}
		request := mock.requests[0]
		if "DELETE" != request.method {
			t.Errorf("method = %s, want DELETE", request.method)
		}
		if want := "/dav/cal/user@example.com/personal/series-1.ics"; want != request.uri {
			t.Errorf("uri = %q, want %q", request.uri, want)
		}
		if "" != request.body {
			t.Errorf("body = %q, want none", request.body)
		}
	}
}

func TestDeleteCalendarEventRequiresAnEventID(t *testing.T) {
	mock := newCalDAVServer(t)
	f := newDiscoveryFixture(t, mock)

	// A truly empty id is refused before any request (PHP: !$sEventId).
	document := runPluginAction(t, f, actionParams(f, map[string]any{"EventId": ""}), "DeleteCalendarEvent")

	if "Event ID required" != document["error"] {
		t.Errorf("error = %v", document["error"])
	}
	if 0 != len(mock.requests) {
		t.Errorf("an empty id must not reach the server: %#v", mock.requests)
	}

	// Whitespace is not empty for PHP, so the request is made and the server
	// decides (the fixture answers the calendar home multistatus, a 207).
	document = runPluginAction(t, f, actionParams(f, map[string]any{"EventId": "  "}), "DeleteCalendarEvent")

	if false != document["success"] {
		t.Errorf("success = %v, want false", document["success"])
	}
	if 1 != len(mock.requests) {
		t.Errorf("the plugin made %d requests, want 1", len(mock.requests))
	}
}

func TestDeleteCalendarEventWithoutAnAccount(t *testing.T) {
	mock := newCalDAVServer(t)
	f := newDiscoveryFixture(t, mock)

	guest := &testActions{params: map[string]any{"EventId": "x"}, main: f.main, env: f.env}

	document := runPluginAction(t, f, guest, "DeleteCalendarEvent")

	if "Please log in first" != document["error"] {
		t.Errorf("error = %v", document["error"])
	}
	if 0 != len(mock.requests) {
		t.Errorf("a guest must not reach the CalDAV server: %#v", mock.requests)
	}
}

func TestEventActionsWithoutAConfiguration(t *testing.T) {
	mock := newCalDAVServer(t)
	f := newFixture(t, func(config map[string]any) {
		config["caldav_server"] = mock.server.URL + "/dav/cal"
		config["auto_sync"] = false
	})
	f.instance.HTTP = mock.server.Client()

	for _, action := range []string{"UpdateCalendarEvent", "DeleteCalendarEvent"} {
		document := runPluginAction(t, f, actionParams(f, map[string]any{
			"EventId": "series-1",
			"Title":   "Standup",
			"Start":   "2025-11-06T14:30:00.000Z",
			"End":     "2025-11-06T15:30:00.000Z",
		}), action)

		if "Calendar not configured" != document["error"] {
			t.Errorf("%s error = %v", action, document["error"])
		}
	}

	if 0 != len(mock.requests) {
		t.Errorf("an unconfigured account must not reach the server: %#v", mock.requests)
	}
}
