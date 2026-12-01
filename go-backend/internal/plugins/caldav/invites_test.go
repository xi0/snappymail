package caldav

// The step 32 acceptance checks: the invite helpers (parseInvite, inviteProp,
// inviteAttendees, convertTzidLine, prepareImportIcs, removeVtimezoneBlocks,
// buildMethodIcs, buildReplyIcs, chunkSplit), the iTIP MIME message of
// sendCalendarMail() and the six actions GetContacts, ImportCalendarEvent,
// RespondToEvent, ProcessEventReply, RemoveCalendarEvent and SendInvitations
// against the mock CalDAV server with a recording mail transport.

import (
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/xi0/snappymail/go-backend/internal/account"
	"github.com/xi0/snappymail/go-backend/internal/contacts"
)

// recordedMailMessage is one message the recording transport received.
type recordedMailMessage struct {
	from       string
	recipients []string
	data       string
}

// recordingMail is the MailTransport of the tests.
type recordingMail struct {
	messages []recordedMailMessage
	err      error
}

// Send records the message (or returns err).
func (m *recordingMail) Send(_ *account.Account, from string, recipients []string, data []byte) error {
	if nil != m.err {
		return m.err
	}
	m.messages = append(m.messages, recordedMailMessage{
		from:       from,
		recipients: recipients,
		data:       string(data),
	})
	return nil
}

// inviteIcs is a received invite: METHOD:REQUEST, a VTIMEZONE, a TZID start/end,
// an organizer and two attendees (the local account included).
const inviteIcs = `BEGIN:VCALENDAR
METHOD:REQUEST
PRODID:-//Mock//EN
VERSION:2.0
BEGIN:VTIMEZONE
TZID:Europe/Berlin
BEGIN:STANDARD
DTSTART:19701025T030000
TZOFFSETFROM:+0200
TZOFFSETTO:+0100
END:STANDARD
END:VTIMEZONE
BEGIN:VEVENT
UID:invite-1@example.com
DTSTAMP:20251101T100000Z
DTSTART;TZID=Europe/Berlin:20251106T143000
DTEND;TZID=Europe/Berlin:20251106T153000
SUMMARY:Project\, sync
SEQUENCE:3
LOCATION:Room 1
ORGANIZER;CN="Org Name":mailto:org@example.com
ATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE;CN=Jane:mailto:jane@example.com
ATTENDEE;PARTSTAT=ACCEPTED:mailto:user@example.com
END:VEVENT
END:VCALENDAR
`

// replyIcs is the METHOD:REPLY of the participant jane.
const replyIcs = `BEGIN:VCALENDAR
METHOD:REPLY
VERSION:2.0
BEGIN:VEVENT
UID:invite-1@example.com
DTSTAMP:20251102T090000Z
ORGANIZER:mailto:org@example.com
ATTENDEE;PARTSTAT=ACCEPTED:mailto:jane@example.com
END:VEVENT
END:VCALENDAR
`

func TestInitRegistersTheStep32Surface(t *testing.T) {
	f := newFixture(t, nil)

	for _, action := range []string{
		"GetContacts",
		"SendInvitations",
		"ProcessEventReply",
		"ImportCalendarEvent",
		"RespondToEvent",
		"RemoveCalendarEvent",
	} {
		if !f.manager.HasAdditionalJSON("DoPlugin" + action) {
			t.Errorf("DoPlugin%s must be registered", action)
		}
	}
}

/* --------------------------------------------------------------- helpers */

func TestParseInvite(t *testing.T) {
	invite := parseInvite(inviteIcs)

	if "REQUEST" != invite.Method {
		t.Errorf("method = %q, want REQUEST", invite.Method)
	}

	if got := inviteProp(invite, "UID", ""); "invite-1@example.com" != got {
		t.Errorf("UID = %q", got)
	}
	// The TEXT escapes are still in place here (inviteProp returns the raw value).
	if got := inviteProp(invite, "SUMMARY", ""); `Project\, sync` != got {
		t.Errorf("SUMMARY = %q", got)
	}
	if got := inviteProp(invite, "MISSING", "fallback"); "fallback" != got {
		t.Errorf("missing property = %q, want the default", got)
	}

	attendees := inviteAttendees(invite)
	if 2 != len(attendees) {
		t.Fatalf("attendees = %#v, want two", attendees)
	}
	if "jane@example.com" != attendees[0].Email || "Jane" != attendees[0].Name || "NEEDS-ACTION" != attendees[0].Partstat {
		t.Errorf("attendees[0] = %#v", attendees[0])
	}
	if "user@example.com" != attendees[1].Email || "ACCEPTED" != attendees[1].Partstat {
		t.Errorf("attendees[1] = %#v", attendees[1])
	}
}

func TestConvertTzidLine(t *testing.T) {
	// A local time is converted to UTC and the TZID parameter is dropped.
	if _, ok := icalLocation("Europe/Berlin"); ok {
		lines := convertTzidLine("DTSTART;TZID=Europe/Berlin:20251106T143000")
		if 1 != len(lines) || "DTSTART:20251106T133000Z" != lines[0] {
			t.Errorf("convertTzidLine(DTSTART) = %#v", lines)
		}
	}

	// An RDATE list becomes one line per value.
	lines := convertTzidLine("RDATE;TZID=UTC:20251106T143000,20251107T143000")
	if want := []string{"RDATE:20251106T143000Z", "RDATE:20251107T143000Z"}; strings.Join(want, "|") != strings.Join(lines, "|") {
		t.Errorf("convertTzidLine(RDATE) = %#v, want %#v", lines, want)
	}

	// A value that is not a convertible local time is kept untouched.
	for _, line := range []string{
		"DTSTART:20251106T143000Z",
		"DTSTART;TZID=Unknown/Zone:20251106T143000",
		"SUMMARY;TZID=UTC:something",
		"nonsense",
	} {
		if lines := convertTzidLine(line); 1 != len(lines) || line != lines[0] {
			t.Errorf("convertTzidLine(%q) = %#v, want the line unchanged", line, lines)
		}
	}
}

func TestPrepareImportIcs(t *testing.T) {
	prepared := prepareImportIcs(inviteIcs, "invite-1@example.com", "user@example.com")

	// METHOD belongs to the iTIP transport, not to the stored object.
	if strings.Contains(prepared, "METHOD:") {
		t.Errorf("prepareImportIcs() kept the METHOD: %q", prepared)
	}
	// The TZID references were resolved, so the VTIMEZONE blocks are dropped.
	if strings.Contains(prepared, "TZID=") || strings.Contains(prepared, "VTIMEZONE") {
		t.Errorf("prepareImportIcs() kept the TZID/VTIMEZONE: %q", prepared)
	}
	if !strings.Contains(prepared, "DTSTART:20251106T133000Z") ||
		!strings.Contains(prepared, "DTEND:20251106T143000Z") {
		t.Errorf("prepareImportIcs() did not convert the times: %q", prepared)
	}
	// The local account is already an attendee, so no line is added.
	if 2 != strings.Count(prepared, "ATTENDEE") {
		t.Errorf("prepareImportIcs() = %d ATTENDEE lines, want 2: %q", strings.Count(prepared, "ATTENDEE"), prepared)
	}

	// An event without UID/DTSTAMP/local attendee gets them added.
	minimal := "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nSUMMARY:Meeting\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	prepared = prepareImportIcs(minimal, "generated-1", "user@example.com")
	for _, fragment := range []string{
		"UID:generated-1",
		"DTSTAMP:",
		"ATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:user@example.com",
	} {
		if !strings.Contains(prepared, fragment) {
			t.Errorf("prepareImportIcs() is missing %q: %q", fragment, prepared)
		}
	}
	// The added lines come right before END:VEVENT.
	if !strings.Contains(prepared, "mailto:user@example.com\r\nEND:VEVENT") {
		t.Errorf("prepareImportIcs() = %q", prepared)
	}
}

func TestRemoveVtimezoneBlocks(t *testing.T) {
	text := "BEGIN:VCALENDAR\r\nBEGIN:VTIMEZONE\r\nTZID:X\r\nEND:VTIMEZONE\r\nBEGIN:VEVENT\r\nUID:1\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	got := removeVtimezoneBlocks(text)
	if strings.Contains(got, "VTIMEZONE") || strings.Contains(got, "TZID:X") {
		t.Errorf("removeVtimezoneBlocks() = %q", got)
	}
	if !strings.Contains(got, "UID:1") {
		t.Errorf("removeVtimezoneBlocks() lost the event: %q", got)
	}
}

func TestBuildMethodIcs(t *testing.T) {
	got := buildMethodIcs(inviteIcs, "request")

	if !strings.Contains(got, "BEGIN:VCALENDAR\r\nMETHOD:REQUEST\r\n") {
		t.Errorf("buildMethodIcs() = %q, want the METHOD right after BEGIN:VCALENDAR", got)
	}
	// A pre-existing METHOD is removed (there is exactly one).
	if 1 != strings.Count(got, "METHOD:") {
		t.Errorf("buildMethodIcs() has %d METHOD lines: %q", strings.Count(got, "METHOD:"), got)
	}
	// The lines are trimmed and terminated.
	if !strings.HasSuffix(got, "END:VCALENDAR\r\n") {
		t.Errorf("buildMethodIcs() = %q, want a terminated document", got)
	}
}

func TestBuildReplyIcs(t *testing.T) {
	body := maskDTSTAMP(buildReplyIcs(
		"invite-1@example.com",
		"org@example.com",
		"user@example.com",
		"ACCEPTED",
		"Project sync",
		"3",
		"20251106T143000Z",
	))

	want := icsText([]string{
		"BEGIN:VCALENDAR",
		"VERSION:2.0",
		"PRODID:-//Mailbux//CalDAV Plugin//EN",
		"METHOD:REPLY",
		"BEGIN:VEVENT",
		"UID:invite-1@example.com",
		"DTSTAMP:<now>",
		"RECURRENCE-ID:20251106T143000Z",
		"SEQUENCE:3",
		"SUMMARY:Project sync",
		"ORGANIZER:mailto:org@example.com",
		"ATTENDEE;PARTSTAT=ACCEPTED:mailto:user@example.com",
		"END:VEVENT",
		"END:VCALENDAR",
	})

	if want != body {
		t.Errorf("buildReplyIcs() =\n%q\nwant\n%q", body, want)
	}

	// An organizer already carrying "mailto:" is not prefixed twice, and a
	// non-numeric SEQUENCE is dropped.
	plain := buildReplyIcs("uid", "mailto:org@example.com", "a@example.com", "DECLINED", "", "x", "")
	if strings.Contains(plain, "mailto:mailto:") {
		t.Errorf("buildReplyIcs() double prefixed the organizer: %q", plain)
	}
	if strings.Contains(plain, "SEQUENCE") {
		t.Errorf("buildReplyIcs() kept a non-numeric SEQUENCE: %q", plain)
	}
}

func TestChunkSplit(t *testing.T) {
	if got := chunkSplit("abcdefgh", 3, "\r\n"); "abc\r\ndef\r\ngh\r\n" != got {
		t.Errorf("chunkSplit() = %q", got)
	}
	if got := chunkSplit("", 76, "\r\n"); "" != got {
		t.Errorf("chunkSplit(empty) = %q", got)
	}
	if got := chunkSplit("ab", 76, "\r\n"); "ab\r\n" != got {
		t.Errorf("chunkSplit(short) = %q", got)
	}
}

/* ----------------------------------------------------------------- mail */

// calendarPart decodes the base64 text/calendar attachment of a raw message.
func calendarPart(t *testing.T, raw string) string {
	t.Helper()

	const marker = "Content-Transfer-Encoding: base64\r\n\r\n"
	start := strings.Index(raw, marker)
	if 0 <= start {
		start += len(marker)
		end := strings.Index(raw[start:], "\r\n--")
		if 0 <= end {
			encoded := strings.ReplaceAll(raw[start:start+end], "\r\n", "")
			if decoded, err := base64.StdEncoding.DecodeString(encoded); nil == err {
				return string(decoded)
			}
		}
	}

	t.Fatalf("the message has no base64 calendar part:\n%s", raw)
	return ""
}

func TestSendCalendarMailBuildsTheMultipartMessage(t *testing.T) {
	f := newFixture(t, nil)

	mockMail := &recordingMail{}
	f.instance.Mail = mockMail

	requestICS := buildMethodIcs(inviteIcs, "REQUEST")

	err := f.instance.sendCalendarMail(&f.main.Account, "jane@example.com", "user@example.com",
		"User Name", "Invitation: Project sync", "User Name: You are invited.", "request",
		requestICS, "invite.ics")
	if nil != err {
		t.Fatalf("sendCalendarMail: %v", err)
	}

	if 1 != len(mockMail.messages) {
		t.Fatalf("the transport got %d messages, want 1", len(mockMail.messages))
	}
	message := mockMail.messages[0]
	if "user@example.com" != message.from || 1 != len(message.recipients) || "jane@example.com" != message.recipients[0] {
		t.Errorf("envelope = %q %v", message.from, message.recipients)
	}

	raw := message.data
	for _, fragment := range []string{
		"From: User Name <user@example.com>\r\n",
		"To: <jane@example.com>\r\n",
		"Subject: Invitation: Project sync\r\n",
		"MIME-Version: 1.0\r\n",
		`Content-Type: multipart/mixed; boundary="mailbux-caldav-`,
		`Content-Type: text/plain; charset="utf-8"`,
		`Content-Type: text/calendar; charset="utf-8"; method=REQUEST; name="invite.ics"`,
		`Content-Disposition: attachment; filename="invite.ics"`,
		"Content-Transfer-Encoding: base64",
		"User Name: You are invited.",
	} {
		if !strings.Contains(raw, fragment) {
			t.Errorf("the message is missing %q:\n%s", fragment, raw)
		}
	}
	// The calendar part is the iTIP REQUEST of the stored event.
	if got := calendarPart(t, raw); requestICS != got {
		t.Errorf("calendar part =\n%q\nwant\n%q", got, requestICS)
	}
	// The base64 payload is chunked at 76 characters, like chunk_split().
	for _, line := range strings.Split(raw, "\r\n") {
		if 76 < len(line) && !strings.Contains(line, ": ") {
			t.Errorf("line of %d characters is not chunked: %q", len(line), line)
		}
	}
}

func TestSendCalendarMailReportsTheTransportError(t *testing.T) {
	f := newFixture(t, nil)
	f.instance.Mail = &recordingMail{err: io.ErrUnexpectedEOF}

	if err := f.instance.sendCalendarMail(&f.main.Account, "jane@example.com", "user@example.com",
		"", "Subject", "Body", "REQUEST", "BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n", "invite.ics"); nil == err {
		t.Error("sendCalendarMail() must report the transport failure")
	}
}

/* -------------------------------------------------------------- actions */

func TestGetContactsListsTheAddressBook(t *testing.T) {
	f := newFixture(t, nil)

	actions := f.actions(&f.main.Account)
	actions.params = map[string]any{"Search": " jan ", "Limit": 5}
	actions.addresses = []contacts.Address{
		{Name: "Jane Doe", Email: "jane@example.com"},
		{Name: "Bob", Email: "bob@example.net"},
	}

	document := runPluginAction(t, f, actions, "GetContacts")

	list, _ := document["contacts"].([]any)
	if 2 != len(list) {
		t.Fatalf("contacts = %#v", document["contacts"])
	}
	first, _ := list[0].(map[string]any)
	if "jane@example.com" != first["email"] || "Jane Doe" != first["name"] {
		t.Errorf("contacts[0] = %#v", list[0])
	}

	// The search is trimmed and the limit clamped to 10..200.
	if "jan" != actions.contactSearch {
		t.Errorf("search = %q, want the trimmed value", actions.contactSearch)
	}
	if 10 != actions.contactLimit {
		t.Errorf("limit = %d, want the clamped 10", actions.contactLimit)
	}

	actions.params = map[string]any{"Limit": 1000}
	runPluginAction(t, f, actions, "GetContacts")
	if 200 != actions.contactLimit {
		t.Errorf("limit = %d, want the clamped 200", actions.contactLimit)
	}
}

func TestGetContactsWithoutAnAccount(t *testing.T) {
	f := newFixture(t, nil)

	guest := &testActions{params: map[string]any{}, main: f.main, env: f.env}

	document := runPluginAction(t, f, guest, "GetContacts")

	if list, _ := document["contacts"].([]any); 0 != len(list) {
		t.Errorf("contacts = %#v, want none", document["contacts"])
	}
	if "Please log in first" != document["error"] {
		t.Errorf("error = %v", document["error"])
	}
}

func TestImportCalendarEvent(t *testing.T) {
	f, mock := updateEventFixture(t, nil, http.StatusCreated)

	document := runPluginAction(t, f, actionParams(f, map[string]any{
		"Ics":        inviteIcs,
		"CalendarId": "personal",
	}), "ImportCalendarEvent")

	if true != document["success"] {
		t.Fatalf("ImportCalendarEvent = %#v", document)
	}
	if "invite-1@example.com" != document["uid"] || "personal" != document["calendarId"] {
		t.Errorf("uid/calendarId = %v/%v", document["uid"], document["calendarId"])
	}

	if 1 != len(mock.requests) {
		t.Fatalf("the plugin made %d requests, want the PUT", len(mock.requests))
	}
	put := mock.requests[0]
	if "PUT" != put.method {
		t.Errorf("method = %s, want PUT", put.method)
	}
	if want := "/dav/cal/user@example.com/personal/invite-1%40example.com.ics"; want != put.uri {
		t.Errorf("uri = %q, want %q", put.uri, want)
	}
	if "text/calendar; charset=utf-8" != put.header.Get("Content-Type") {
		t.Errorf("Content-Type = %q", put.header.Get("Content-Type"))
	}

	// The stored resource is the sanitised invite: no METHOD, no VTIMEZONE, the
	// times converted to UTC.
	for _, fragment := range []string{"UID:invite-1@example.com", "DTSTART:20251106T133000Z", "DTEND:20251106T143000Z"} {
		if !strings.Contains(put.body, fragment) {
			t.Errorf("PUT body is missing %q:\n%s", fragment, put.body)
		}
	}
	for _, fragment := range []string{"METHOD:", "VTIMEZONE", "TZID="} {
		if strings.Contains(put.body, fragment) {
			t.Errorf("PUT body still carries %q:\n%s", fragment, put.body)
		}
	}
}

func TestImportCalendarEventGeneratesAMissingUid(t *testing.T) {
	f, mock := updateEventFixture(t, nil, http.StatusCreated)

	withoutUID := strings.ReplaceAll(inviteIcs, "UID:invite-1@example.com\n", "")

	document := runPluginAction(t, f, actionParams(f, map[string]any{
		"Ics": withoutUID,
	}), "ImportCalendarEvent")

	if true != document["success"] {
		t.Fatalf("ImportCalendarEvent = %#v", document)
	}

	uid := phpString(document["uid"])
	// uniqid('invite-', true) . '@' . Sha1Rand(config.User)
	if !strings.HasPrefix(uid, "invite-") || !strings.Contains(uid, "@") {
		t.Errorf("uid = %q, want the uniqid('invite-', true) shape", uid)
	}
	if !strings.Contains(mock.requests[0].body, "UID:"+uid) {
		t.Errorf("the generated uid is missing from the resource:\n%s", mock.requests[0].body)
	}
}

func TestImportCalendarEventMergesAnOccurrenceOverride(t *testing.T) {
	existing := icsText(seriesIcs)
	f, mock := updateEventFixture(t, &existing, http.StatusNoContent)

	occurrence := strings.ReplaceAll(inviteIcs, "UID:invite-1@example.com\n",
		"UID:series-1\nRECURRENCE-ID:20251127T143000Z\n")
	occurrence = strings.ReplaceAll(occurrence, "DTSTART;TZID=Europe/Berlin:20251106T143000", "DTSTART:20251127T160000Z")
	occurrence = strings.ReplaceAll(occurrence, "DTEND;TZID=Europe/Berlin:20251106T153000", "DTEND:20251127T170000Z")

	document := runPluginAction(t, f, actionParams(f, map[string]any{
		"Ics":        occurrence,
		"CalendarId": "personal",
	}), "ImportCalendarEvent")

	if true != document["success"] {
		t.Fatalf("ImportCalendarEvent = %#v", document)
	}

	// A GET of the stored series, then the merged PUT.
	if 2 != len(mock.requests) {
		t.Fatalf("the plugin made %d requests, want the GET and the PUT", len(mock.requests))
	}
	put := mock.requests[1].body
	if !strings.Contains(put, "RRULE:FREQ=WEEKLY") {
		t.Errorf("the merge lost the master: %s", put)
	}
	if 1 != strings.Count(put, "RECURRENCE-ID:20251127T143000Z") {
		t.Errorf("the override was not merged:\n%s", put)
	}
}

func TestImportCalendarEventValidation(t *testing.T) {
	mock := newCalDAVServer(t)
	f := newDiscoveryFixture(t, mock)

	// An unparsable invite never reaches the server.
	document := runPluginAction(t, f, actionParams(f, map[string]any{"Ics": "nonsense"}), "ImportCalendarEvent")
	if "Invalid calendar invite" != document["error"] {
		t.Errorf("error = %v", document["error"])
	}
	if 0 != len(mock.requests) {
		t.Errorf("an invalid invite must not reach the server: %#v", mock.requests)
	}

	// A guest gets the login error.
	guest := &testActions{params: map[string]any{"Ics": inviteIcs}, main: f.main, env: f.env}
	if document := runPluginAction(t, f, guest, "ImportCalendarEvent"); "Please log in first" != document["error"] {
		t.Errorf("guest error = %v", document["error"])
	}
}

func TestImportCalendarEventHonoursAllowInvites(t *testing.T) {
	mock := newCalDAVServer(t)
	f := newDiscoveryFixture(t, mock)

	// allow_invites = false comes from configs/plugin-caldav.json.
	f.manager.Config(name).Set("allow_invites", false)

	document := runPluginAction(t, f, actionParams(f, map[string]any{"Ics": inviteIcs}), "ImportCalendarEvent")

	if "Calendar invites are disabled" != document["error"] {
		t.Errorf("error = %v", document["error"])
	}
	if 0 != len(mock.requests) {
		t.Errorf("a disabled invite must not reach the server: %#v", mock.requests)
	}
}

func TestRespondToEvent(t *testing.T) {
	existing := icsText(seriesIcs)
	// The stored series uses the uid of the invite.
	existing = strings.ReplaceAll(existing, "UID:series-1", "UID:invite-1@example.com")
	existing = strings.ReplaceAll(existing, "ATTENDEE", "X-ATTENDEE")

	f, mock := updateEventFixture(t, &existing, http.StatusNoContent)
	f.main.SetName("User Name")
	mockMail := &recordingMail{}
	f.instance.Mail = mockMail

	document := runPluginAction(t, f, actionParams(f, map[string]any{
		"Ics":        inviteIcs,
		"Response":   "accepted",
		"CalendarId": "personal",
		"Uid":        "invite-1@example.com",
	}), "RespondToEvent")

	if true != document["success"] {
		t.Fatalf("RespondToEvent = %#v", document)
	}
	if "ACCEPTED" != document["response"] {
		t.Errorf("response = %v, want the upper cased value", document["response"])
	}

	// One iTIP REPLY to the organizer.
	if 1 != len(mockMail.messages) {
		t.Fatalf("the transport got %d messages, want 1", len(mockMail.messages))
	}
	message := mockMail.messages[0]
	if 1 != len(message.recipients) || "org@example.com" != message.recipients[0] {
		t.Errorf("recipients = %v, want the organizer", message.recipients)
	}
	if !strings.Contains(message.data, `Subject: Accepted: Project\, sync`) {
		// The subject uses the raw SUMMARY value (the PHP code does not unescape
		// it for the reply, unlike the invitation).
		t.Errorf("subject = %q, want the raw summary", firstLine(message.data, "Subject: "))
	}
	reply := calendarPart(t, message.data)
	for _, fragment := range []string{
		"METHOD:REPLY",
		"UID:invite-1@example.com",
		"ORGANIZER:mailto:org@example.com",
		"ATTENDEE;PARTSTAT=ACCEPTED:mailto:user@example.com",
	} {
		if !strings.Contains(reply, fragment) {
			t.Errorf("the REPLY is missing %q:\n%s", fragment, reply)
		}
	}

	// The stored event was fetched and its local attendee updated. The fixture
	// event has no ATTENDEE line for the account, so only the GET happened.
	if 0 == len(mock.requests) || "GET" != mock.requests[0].method {
		t.Errorf("requests = %#v, want the PARTSTAT GET", mock.requests)
	}
}

func TestRespondToEventValidatesTheResponse(t *testing.T) {
	f, mock := updateEventFixture(t, nil, http.StatusNoContent)
	f.instance.Mail = &recordingMail{}

	for _, params := range []map[string]any{
		{"Ics": inviteIcs, "Response": "maybe"},
		// strtoupper() does not trim, so a padded value is invalid as well.
		{"Ics": inviteIcs, "Response": " accepted "},
		{"Ics": "nonsense", "Response": "ACCEPTED"},
		{"Ics": strings.ReplaceAll(inviteIcs, "ORGANIZER;CN=\"Org Name\":mailto:org@example.com\n", ""), "Response": "ACCEPTED"},
	} {
		document := runPluginAction(t, f, actionParams(f, params), "RespondToEvent")
		if false != document["success"] {
			t.Errorf("RespondToEvent(%v) = %#v, want a failure", params, document)
		}
		if _, ok := document["error"]; !ok {
			t.Errorf("RespondToEvent(%v) has no error: %#v", params, document)
		}
	}

	if 0 != len(mock.requests) {
		t.Errorf("an invalid response must not reach the server: %#v", mock.requests)
	}
}

func TestProcessEventReply(t *testing.T) {
	existing := icsText([]string{
		"BEGIN:VCALENDAR",
		"VERSION:2.0",
		"BEGIN:VEVENT",
		"UID:invite-1@example.com",
		"DTSTAMP:20251101T100000Z",
		"DTSTART:20251106T133000Z",
		"DTEND:20251106T143000Z",
		"SUMMARY:Project sync",
		"ORGANIZER:mailto:org@example.com",
		"ATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:jane@example.com",
		"END:VEVENT",
		"END:VCALENDAR",
	})

	f, mock := updateEventFixture(t, &existing, http.StatusNoContent)

	document := runPluginAction(t, f, actionParams(f, map[string]any{
		"Ics":        replyIcs,
		"CalendarId": "personal",
	}), "ProcessEventReply")

	if true != document["success"] {
		t.Fatalf("ProcessEventReply = %#v", document)
	}
	if "jane@example.com" != document["attendee"] || "ACCEPTED" != document["partstat"] {
		t.Errorf("attendee/partstat = %v/%v", document["attendee"], document["partstat"])
	}

	if 2 != len(mock.requests) {
		t.Fatalf("the plugin made %d requests, want the GET and the PUT", len(mock.requests))
	}
	if "GET" != mock.requests[0].method || "PUT" != mock.requests[1].method {
		t.Errorf("methods = %s/%s, want GET/PUT", mock.requests[0].method, mock.requests[1].method)
	}
	if !strings.Contains(mock.requests[1].body, "ATTENDEE;PARTSTAT=ACCEPTED;RSVP=TRUE:mailto:jane@example.com") {
		t.Errorf("the PARTSTAT was not updated:\n%s", mock.requests[1].body)
	}
}

func TestProcessEventReplyWithoutAMatchingEvent(t *testing.T) {
	// The GET answers 404, so nothing can be updated.
	f, _ := updateEventFixture(t, nil, http.StatusNoContent)

	document := runPluginAction(t, f, actionParams(f, map[string]any{
		"Ics": replyIcs,
	}), "ProcessEventReply")

	if false != document["success"] {
		t.Errorf("success = %v, want false", document["success"])
	}
	if "No matching event found in your calendar" != document["error"] {
		t.Errorf("error = %v", document["error"])
	}
}

func TestRemoveCalendarEventOccurrence(t *testing.T) {
	existing := icsText(seriesIcs)
	f, mock := updateEventFixture(t, &existing, http.StatusNoContent)

	document := runPluginAction(t, f, actionParams(f, map[string]any{
		"EventId":      "series-1",
		"CalendarId":   "personal",
		"Mode":         "occurrence",
		"RecurrenceId": "20251127T143000Z",
	}), "RemoveCalendarEvent")

	if true != document["success"] || "occurrence" != document["mode"] {
		t.Fatalf("RemoveCalendarEvent = %#v", document)
	}

	if 2 != len(mock.requests) {
		t.Fatalf("the plugin made %d requests, want the GET and the PUT", len(mock.requests))
	}
	if !strings.Contains(mock.requests[1].body, "EXDATE:20251127T143000Z") {
		t.Errorf("the EXDATE was not added:\n%s", mock.requests[1].body)
	}
	if !strings.Contains(mock.requests[1].body, "RRULE:FREQ=WEEKLY") {
		t.Errorf("the series was lost:\n%s", mock.requests[1].body)
	}
}

func TestRemoveCalendarEventSeries(t *testing.T) {
	cases := []struct {
		status  int
		success any
	}{
		{http.StatusNoContent, true},
		{http.StatusOK, true},
		// Already gone is the desired end state.
		{http.StatusNotFound, true},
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
		}), "RemoveCalendarEvent")

		if test.success != document["success"] {
			t.Errorf("DELETE %d: success = %v (%v)", status, document["success"], document["error"])
		}
		if true == test.success && "series" != document["mode"] {
			t.Errorf("DELETE %d: mode = %v", status, document["mode"])
		}

		if 1 != len(mock.requests) || "DELETE" != mock.requests[0].method {
			t.Errorf("DELETE %d: requests = %#v", status, mock.requests)
		}
	}
}

func TestRemoveCalendarEventRequiresAnEventID(t *testing.T) {
	f, mock := updateEventFixture(t, nil, http.StatusNoContent)

	document := runPluginAction(t, f, actionParams(f, map[string]any{"EventId": ""}), "RemoveCalendarEvent")

	if "Event ID required" != document["error"] {
		t.Errorf("error = %v", document["error"])
	}
	if 0 != len(mock.requests) {
		t.Errorf("an empty id must not reach the server: %#v", mock.requests)
	}
}

func TestSendInvitations(t *testing.T) {
	mock := newCalDAVServer(t)
	mock.handler = func(w http.ResponseWriter, r *http.Request, _ string) {
		if http.MethodGet != r.Method {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, inviteIcs)
	}

	f := newDiscoveryFixture(t, mock)
	mockMail := &recordingMail{}
	f.instance.Mail = mockMail

	document := runPluginAction(t, f, actionParams(f, map[string]any{
		"EventId":    "invite-1@example.com",
		"CalendarId": "personal",
	}), "SendInvitations")

	if true != document["success"] {
		t.Fatalf("SendInvitations = %#v", document)
	}
	if 1.0 != document["sent"] && 1 != document["sent"] {
		t.Errorf("sent = %v, want 1", document["sent"])
	}
	if 1.0 != document["total"] && 1 != document["total"] {
		t.Errorf("total = %v, want 1", document["total"])
	}
	if "invite-1@example.com" != document["uid"] {
		t.Errorf("uid = %v", document["uid"])
	}

	// The GET of the stored event.
	if 1 != len(mock.requests) || "GET" != mock.requests[0].method {
		t.Fatalf("requests = %#v, want the GET", mock.requests)
	}
	if want := "/dav/cal/user@example.com/personal/invite-1%40example.com.ics"; want != mock.requests[0].uri {
		t.Errorf("uri = %q, want %q", mock.requests[0].uri, want)
	}

	// The organizer (the account itself) is not invited, only jane.
	if 1 != len(mockMail.messages) {
		t.Fatalf("the transport got %d messages, want 1", len(mockMail.messages))
	}
	message := mockMail.messages[0]
	if 1 != len(message.recipients) || "jane@example.com" != message.recipients[0] {
		t.Errorf("recipients = %v, want jane", message.recipients)
	}

	// The invitation carries the server copy with METHOD:REQUEST.
	if got, want := calendarPart(t, message.data), buildMethodIcs(inviteIcs, "REQUEST"); got != want {
		t.Errorf("the invitation ICS =\n%q\nwant\n%q", got, want)
	}
	for _, fragment := range []string{
		"Subject: Invitation: Project, sync",
		`method=REQUEST; name="invite.ics"`,
	} {
		if !strings.Contains(message.data, fragment) {
			t.Errorf("the message is missing %q:\n%s", fragment, message.data)
		}
	}
}

func TestSendInvitationsReportsAMailFailure(t *testing.T) {
	mock := newCalDAVServer(t)
	mock.handler = func(w http.ResponseWriter, _ *http.Request, _ string) {
		w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, inviteIcs)
	}

	f := newDiscoveryFixture(t, mock)
	f.instance.Mail = &recordingMail{err: io.ErrUnexpectedEOF}

	document := runPluginAction(t, f, actionParams(f, map[string]any{
		"EventId": "invite-1@example.com",
	}), "SendInvitations")

	if false != document["success"] {
		t.Errorf("success = %v, want false", document["success"])
	}
	message := phpString(document["error"])
	if !strings.HasPrefix(message, "Failed to send invitations") || !strings.Contains(message, "jane@example.com") {
		t.Errorf("error = %v", document["error"])
	}
}

func TestSendInvitationsWithoutParticipants(t *testing.T) {
	// Only the organizer, so there is nobody to invite.
	onlyOrganizer := strings.ReplaceAll(inviteIcs,
		"ATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE;CN=Jane:mailto:jane@example.com\n", "")
	onlyOrganizer = strings.ReplaceAll(onlyOrganizer, "ATTENDEE;PARTSTAT=ACCEPTED:mailto:user@example.com\n", "")

	mock := newCalDAVServer(t)
	mock.handler = func(w http.ResponseWriter, _ *http.Request, _ string) {
		w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, onlyOrganizer)
	}

	f := newDiscoveryFixture(t, mock)
	f.instance.Mail = &recordingMail{}

	document := runPluginAction(t, f, actionParams(f, map[string]any{
		"EventId": "invite-1@example.com",
	}), "SendInvitations")

	if false != document["success"] {
		t.Errorf("success = %v, want false", document["success"])
	}
	if "No participants to invite" != document["error"] {
		t.Errorf("error = %v", document["error"])
	}
}

// firstLine returns the line starting with prefix (for a log message).
func firstLine(text, prefix string) string {
	for _, line := range strings.Split(text, "\r\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}
