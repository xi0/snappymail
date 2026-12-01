package caldav

// Calendar invites received as .ics attachments, participants and iTIP mail:
// the port of the "Calendar invites received as .ics attachments" block of
// plugins/caldav/index.php (lines 2010–2500: unfoldIcs, parseInvite, inviteProp,
// inviteMailAddress, escapeICSText/unescapeICSText, convertTzidLine,
// prepareImportIcs, removeVtimezoneBlocks, parseAttendeeLines,
// parseOrganizerLine, parseAttendeeInput, escapeICSParamValue,
// buildAttendeeLines, readAttendeesParam, inviteAttendees, buildMethodIcs) and
// the actions of lines 2500–3050 (DoGetContacts, DoSendInvitations,
// DoProcessEventReply, buildReplyIcs, DoImportCalendarEvent, DoRespondToEvent,
// DoRemoveCalendarEvent, sendInviteReply, updateEventPartstat).
//
// The helper functions that already existed for the create/update path live in
// ical.go (unfoldIcs, escapeICSText, unescapeICSText, inviteMailAddress,
// parseAttendeeLines, parseOrganizerLine, parseAttendeeInput,
// escapeICSParamValue, buildAttendeeLines, readAttendeesParam); this file adds
// the invite-specific ones and the actions built on them. The iTIP transport
// (sendCalendarMail/sendInviteReply) is in mail.go.
//
// The JSON shapes are what plugins/caldav/message.js consumes:
//
//	GetContacts            {"contacts":[{"email","name"}]}
//	ImportCalendarEvent    {"success","uid","calendarId"}
//	RespondToEvent         {"success","response"}
//	ProcessEventReply      {"success","attendee","partstat"}
//	RemoveCalendarEvent    {"success","mode"}
//	SendInvitations        {"success","sent","total","uid"}

import (
	"regexp"
	"strings"

	"github.com/xi0/snappymail/go-backend/internal/contacts"
	"github.com/xi0/snappymail/go-backend/internal/plugin"
)

// contactSource is the optional Actions extension that exposes the address book
// (Actions\Contacts::AddressBookProvider() reduced to name/address pairs).
// *handler.Context implements it.
type contactSource interface {
	ContactAddresses(search string, limit int) []contacts.Address
}

// invitePartstatPattern is the '/PARTSTAT=[^;:]+/i' match of updateEventPartstat().
var invitePartstatPattern = regexp.MustCompile(`(?i)PARTSTAT=[^;:]+`)

// inviteProperty is one parameterized property of an invite VEVENT.
type inviteProperty struct {
	// Params is the parameter map of the property line (names uppercased).
	Params map[string]string
	// Value is the raw property value (TEXT escapes not yet removed).
	Value string
}

// inviteDocument is the parseInvite() result: the VCALENDAR METHOD and the
// properties of the first VEVENT, grouped by their uppercased name.
type inviteDocument struct {
	// Method is the upper cased METHOD property ("" when absent).
	Method string
	// Properties holds every VEVENT property in document order.
	Properties map[string][]inviteProperty
}

/* ------------------------------------------------------------- invites */

// parseInvite is CaldavPlugin::parseInvite(): the first VEVENT of an iCalendar
// text with its METHOD.
//
// PHP compares the BEGIN/END markers case-sensitively here (unlike
// parseICalendar()), which is reproduced because a folded or lower cased
// component marker does not reach this code path in practice.
func parseInvite(ics string) inviteDocument {
	result := inviteDocument{Properties: map[string][]inviteProperty{}}
	inEvent := false

	for _, line := range unfoldIcs(ics) {
		if "BEGIN:VEVENT" == line {
			inEvent = true
			continue
		}
		if "END:VEVENT" == line {
			inEvent = false
			continue
		}

		position := strings.IndexByte(line, ':')
		if 0 > position {
			continue
		}

		head := line[:position]
		value := line[position+1:]

		parts := strings.Split(head, ";")
		name := strings.ToUpper(parts[0])
		parts = parts[1:]

		if !inEvent {
			if "METHOD" == name {
				result.Method = strings.ToUpper(phpTrim(value))
			}
			continue
		}

		params := map[string]string{}
		for _, part := range parts {
			pair := strings.SplitN(part, "=", 2)
			if 2 == len(pair) {
				params[strings.ToUpper(phpTrim(pair[0]))] = strings.Trim(pair[1], `"`)
			}
		}

		result.Properties[name] = append(result.Properties[name], inviteProperty{
			Params: params,
			Value:  value,
		})
	}

	return result
}

// inviteProp is CaldavPlugin::inviteProp(): the first raw value of a VEVENT
// property.
func inviteProp(invite inviteDocument, name, defaultValue string) string {
	properties := invite.Properties[strings.ToUpper(name)]
	if 0 < len(properties) {
		return properties[0].Value
	}
	return defaultValue
}

// inviteAttendees is CaldavPlugin::inviteAttendees(): the ATTENDEE entries of a
// parsed invite as {email,name,partstat}.
func inviteAttendees(invite inviteDocument) []attendee {
	result := []attendee{}

	for _, property := range invite.Properties["ATTENDEE"] {
		email := inviteMailAddress(property.Value)
		if "" == email {
			continue
		}

		name := ""
		if value, ok := property.Params["CN"]; ok {
			name = value
		}

		partstat := "NEEDS-ACTION"
		if value, ok := property.Params["PARTSTAT"]; ok {
			partstat = strings.ToUpper(value)
		}

		result = append(result, attendee{Email: email, Name: name, Partstat: partstat})
	}

	return result
}

// convertTzidLine is CaldavPlugin::convertTzidLine(): rewrite one
// DTSTART/DTEND/RECURRENCE-ID/RDATE/EXDATE line that carries a TZID into an
// explicit UTC value, so the stored event does not depend on a VTIMEZONE
// component being preserved by the CalDAV server.
//
// It returns one or more lines (RDATE/EXDATE may hold a list); a line that is
// not a convertible local time is returned untouched.
func convertTzidLine(line string) []string {
	position := strings.IndexByte(line, ':')
	if 0 > position {
		return []string{line}
	}

	head := line[:position]
	if !containsFold(head, "TZID=") {
		return []string{line}
	}

	switch strings.ToUpper(phpStrtok(head, ";")) {
	case "DTSTART", "DTEND", "RECURRENCE-ID", "RDATE", "EXDATE":
	default:
		return []string{line}
	}

	match := icalTZIDPattern.FindStringSubmatch(head)
	if nil == match {
		return []string{line}
	}

	tzid := strings.Trim(match[1], `"`)
	value := line[position+1:]
	newHead := icalTZIDPattern.ReplaceAllString(head, "")

	out := []string{}
	failed := false

	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		if "" == item {
			continue
		}

		utc, ok := tzidToUtcBasic(item, tzid)
		if !ok {
			failed = true
			break
		}
		out = append(out, newHead+":"+utc)
	}

	// Not a convertible local time (e.g. already UTC or a DATE): keep the
	// original line untouched.
	if failed || 0 == len(out) {
		return []string{line}
	}
	return out
}

// prepareImportIcs is CaldavPlugin::prepareImportIcs(): sanitise a received
// invite so it can be stored as a CalDAV resource — ensure UID/DTSTAMP, drop the
// iTIP METHOD and add the local user as attendee.
func prepareImportIcs(ics, uid, email string) string {
	out := []string{}
	inEvent := false
	hasUID := false
	hasDTSTAMP := false
	hasLocalAttendee := false

	for _, line := range unfoldIcs(ics) {
		if "" == phpTrim(line) {
			continue
		}
		if hasPrefixFold(line, "METHOD:") {
			// METHOD is only used for iTIP transport, not stored on objects.
			continue
		}

		if "BEGIN:VEVENT" == line {
			inEvent = true
			hasUID = false
			hasDTSTAMP = false
			hasLocalAttendee = false
			out = append(out, line)
			continue
		}

		if "END:VEVENT" == line {
			if inEvent {
				if !hasUID {
					out = append(out, "UID:"+uid)
				}
				if !hasDTSTAMP {
					out = append(out, "DTSTAMP:"+icalTimestamp())
				}
				if !hasLocalAttendee && "" != email {
					out = append(out, "ATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:"+email)
				}
			}
			out = append(out, line)
			inEvent = false
			continue
		}

		if inEvent {
			upper := strings.ToUpper(line)
			switch {
			case hasPrefixFold(upper, "UID"):
				hasUID = true
			case hasPrefixFold(upper, "DTSTAMP"):
				hasDTSTAMP = true
			case hasPrefixFold(upper, "ATTENDEE") && containsFold(line, email):
				hasLocalAttendee = true
			}
		}

		out = append(out, convertTzidLine(line)...)
	}

	result := strings.Join(out, "\r\n") + "\r\n"

	// When every TZID reference has been resolved to UTC the VTIMEZONE blocks
	// are no longer needed; drop them so the stored event looks the same as an
	// event created directly by the plugin.
	if !containsFold(result, "TZID=") {
		result = removeVtimezoneBlocks(result)
	}

	return result
}

// removeVtimezoneBlocks is CaldavPlugin::removeVtimezoneBlocks(): an iCalendar
// text without its VTIMEZONE components.
func removeVtimezoneBlocks(ics string) string {
	out := []string{}
	inVtimezone := false

	for _, line := range unfoldIcs(ics) {
		if hasPrefixFold(line, "BEGIN:VTIMEZONE") {
			inVtimezone = true
			continue
		}
		if hasPrefixFold(line, "END:VTIMEZONE") {
			inVtimezone = false
			continue
		}
		if inVtimezone {
			continue
		}
		out = append(out, line)
	}

	return strings.Join(out, "\r\n") + "\r\n"
}

// buildMethodIcs is CaldavPlugin::buildMethodIcs(): an iCalendar text with a
// METHOD property inserted (and any pre-existing METHOD removed), used to build
// the iTIP transport messages.
func buildMethodIcs(ics, method string) string {
	out := []string{}
	inserted := false

	for _, line := range unfoldIcs(ics) {
		trimmed := phpTrim(line)
		if "" == trimmed || hasPrefixFold(trimmed, "METHOD:") {
			continue
		}
		out = append(out, trimmed)
		if !inserted && strings.EqualFold(trimmed, "BEGIN:VCALENDAR") {
			out = append(out, "METHOD:"+strings.ToUpper(method))
			inserted = true
		}
	}

	return strings.Join(out, "\r\n") + "\r\n"
}

// buildReplyIcs is CaldavPlugin::buildReplyIcs(): the iTIP METHOD:REPLY calendar
// object for the current user.
func buildReplyIcs(uid, organizer, participant, partstat, summary, sequence, recurrenceID string) string {
	organizerValue := organizer
	if !hasPrefixFold(organizer, "mailto:") {
		organizerValue = "mailto:" + organizer
	}

	var ics strings.Builder
	ics.WriteString("BEGIN:VCALENDAR\r\n")
	ics.WriteString("VERSION:2.0\r\n")
	ics.WriteString("PRODID:-//Mailbux//CalDAV Plugin//EN\r\n")
	ics.WriteString("METHOD:REPLY\r\n")
	ics.WriteString("BEGIN:VEVENT\r\n")
	ics.WriteString("UID:" + escapeICSText(uid) + "\r\n")
	ics.WriteString("DTSTAMP:" + icalTimestamp() + "\r\n")
	if "" != recurrenceID {
		ics.WriteString("RECURRENCE-ID:" + escapeICSText(recurrenceID) + "\r\n")
	}
	if "" != sequence && isDigits(sequence) {
		ics.WriteString("SEQUENCE:" + sequence + "\r\n")
	}
	if "" != summary {
		ics.WriteString("SUMMARY:" + escapeICSText(summary) + "\r\n")
	}
	ics.WriteString("ORGANIZER:" + organizerValue + "\r\n")
	ics.WriteString("ATTENDEE;PARTSTAT=" + partstat + ":mailto:" + participant + "\r\n")
	ics.WriteString("END:VEVENT\r\n")
	ics.WriteString("END:VCALENDAR\r\n")

	return ics.String()
}

// isDigits is PHP's ctype_digit() for the ASCII digits.
func isDigits(value string) bool {
	if "" == value {
		return false
	}
	for index := 0; index < len(value); index++ {
		if '0' > value[index] || '9' < value[index] {
			return false
		}
	}
	return true
}

/* ------------------------------------------------------------- actions */

// doPluginGetContacts is CaldavPlugin::DoGetContacts(): the address book
// contacts (name + address) for the participant picker.
//
// It degrades gracefully to an empty list when contacts are disabled or the
// request has no account.
func (p *Plugin) doPluginGetContacts(env plugin.Env, ctx plugin.ActionContext) (any, error) {
	respond := func(result map[string]any) (any, error) {
		return ctx.DefaultResponse(result, nil), nil
	}

	request := requestFromActions(ctx)
	if nil == request || nil == request.current {
		return respond(map[string]any{
			"contacts": []any{},
			"error":    msg(env, request, "ERROR_NOT_LOGGED_IN", nil, "Please log in first"),
		})
	}

	search := phpTrim(phpString(ctx.GetParam("Search", "")))
	limit := phpInt(ctx.GetParam("Limit", 50))
	if 10 > limit {
		limit = 10
	}
	if 200 < limit {
		limit = 200
	}

	list := []any{}
	if source, ok := ctx.(contactSource); ok && nil != source {
		for _, address := range source.ContactAddresses(search, limit) {
			list = append(list, map[string]any{
				"email": address.Email,
				"name":  address.Name,
			})
		}
	}

	return respond(map[string]any{"contacts": list})
}

// doPluginSendInvitations is CaldavPlugin::DoSendInvitations(): e-mail an iTIP
// METHOD:REQUEST invitation to every participant of a stored event.
//
// The invitation body is the current server copy of the event, so it always
// matches what is on the calendar.
func (p *Plugin) doPluginSendInvitations(env plugin.Env, ctx plugin.ActionContext) (any, error) {
	respond := func(result map[string]any) (any, error) {
		return ctx.DefaultResponse(result, nil), nil
	}

	fail := func(message string) (any, error) {
		return respond(map[string]any{"success": false, "error": message})
	}

	access := p.calendarAccessFor(env, ctx, "Not logged in", "Calendar not configured")
	if access.failed() {
		return fail(access.errorMessage(env))
	}

	request := access.request
	config := access.config

	eventID := phpTrim(phpString(ctx.GetParam("EventId", "")))
	calendarID := phpString(ctx.GetParam("CalendarId", defaultCalendarID))
	eventURLParam := phpString(ctx.GetParam("EventUrl", ""))

	if "" == eventID {
		return fail(msg(env, request, "ERROR_EVENT_ID_REQUIRED", nil, "Event ID required"))
	}

	eventURL := resolveEventUrl(config, eventURLParam)
	if "" == eventURL {
		eventURL = calendarUrl(config, calendarID) + "/" + rawURLEncode(eventID) + ".ics"
	}

	result := p.makeCalDAVRequest(eventURL, "GET", config.User, access.password, "")
	if 200 != result.Code || phpEmpty(result.Body) {
		return fail(caldavError(env, request, result.Code))
	}

	ics := result.Body
	invite := parseInvite(ics)
	uid := inviteProp(invite, "UID", eventID)
	summary := unescapeICSText(inviteProp(invite, "SUMMARY", ""))
	attendees := inviteAttendees(invite)

	// Only notify real participants (not the organizer themselves).
	organizerEmail := strings.ToLower(phpTrim(config.User))
	filtered := make([]attendee, 0, len(attendees))
	for _, participant := range attendees {
		if strings.ToLower(participant.Email) == organizerEmail {
			continue
		}
		filtered = append(filtered, participant)
	}

	if 0 == len(filtered) {
		return fail(msg(env, request, "ERROR_NO_ATTENDEES", nil, "No participants to invite"))
	}

	replaceSummary := summary
	if "" == replaceSummary {
		replaceSummary = msg(env, request, "CALENDAR", nil, "Calendar")
	}
	fallbackSummary := summary
	if "" == fallbackSummary {
		fallbackSummary = "Calendar"
	}

	requestICS := buildMethodIcs(ics, "REQUEST")

	from := ""
	fromName := ""
	if nil != request.current {
		from = request.current.Email()
		fromName = request.current.Name()
	}
	if "" == fromName {
		fromName = from
	}

	replace := map[string]string{"SUMMARY": replaceSummary}
	subject := msg(env, request, "INVITATION_SUBJECT", replace, "Invitation: "+fallbackSummary)
	body := fromName + ": " + msg(env, request, "INVITATION_BODY", replace,
		`You are invited to "`+fallbackSummary+`".`)

	sent := 0
	sendErrors := []string{}

	for _, participant := range filtered {
		err := p.sendCalendarMail(request.current, participant.Email, from, fromName,
			subject, body, "REQUEST", requestICS, "invite.ics")
		if nil != err {
			sendErrors = append(sendErrors, participant.Email+": "+err.Error())
			continue
		}
		sent++
	}

	if 0 == sent {
		message := msg(env, request, "ERROR_SEND_INVITATIONS", nil, "Failed to send invitations")
		if 0 < len(sendErrors) {
			message += " (" + strings.Join(sendErrors, "; ") + ")"
		}
		return fail(message)
	}

	return respond(map[string]any{
		"success": true,
		"sent":    sent,
		"total":   len(filtered),
		"uid":     uid,
	})
}

// doPluginProcessEventReply is CaldavPlugin::DoProcessEventReply(): register a
// participant's iTIP METHOD:REPLY by updating the PARTSTAT of the matching
// attendee on the stored event.
func (p *Plugin) doPluginProcessEventReply(env plugin.Env, ctx plugin.ActionContext) (any, error) {
	respond := func(result map[string]any) (any, error) {
		return ctx.DefaultResponse(result, nil), nil
	}

	fail := func(message string) (any, error) {
		return respond(map[string]any{"success": false, "error": message})
	}

	request := requestFromActions(ctx)
	if nil == request || nil == request.current {
		return fail(msg(env, request, "ERROR_NOT_LOGGED_IN", nil, "Not logged in"))
	}

	config := calendarConfigFor(env, request)
	if nil == config {
		return fail(msg(env, request, "ERROR_NOT_CONFIGURED", nil, "Calendar not configured"))
	}

	ics := phpString(ctx.GetParam("Ics", ""))
	if "" == phpTrim(ics) || !containsFold(ics, "BEGIN:VEVENT") {
		return fail(msg(env, request, "ERROR_ICS_INVALID", nil, "Invalid calendar invite"))
	}

	invite := parseInvite(ics)
	uid := inviteProp(invite, "UID", "")
	if "" == uid {
		return fail(msg(env, request, "ERROR_EVENT_ID_REQUIRED", nil, "Event ID required"))
	}

	attendees := inviteAttendees(invite)
	if 0 == len(attendees) {
		return fail(msg(env, request, "ERROR_NO_ATTENDEE", nil, "No participant in the response"))
	}
	participant := attendees[0]

	calendarID := phpString(ctx.GetParam("CalendarId", defaultCalendarID))
	recurrenceID := phpTrim(phpString(ctx.GetParam("RecurrenceId", inviteProp(invite, "RECURRENCE-ID", ""))))

	if !p.updateEventPartstat(env, request, calendarID, uid, participant.Email, participant.Partstat, recurrenceID) {
		return fail(msg(env, request, "ERROR_NO_EVENT_TO_REMOVE", nil, "No matching event found in your calendar"))
	}

	return respond(map[string]any{
		"success":  true,
		"attendee": participant.Email,
		"partstat": participant.Partstat,
	})
}

// doPluginImportCalendarEvent is CaldavPlugin::DoImportCalendarEvent(): add a
// received invite to the requested calendar collection.
func (p *Plugin) doPluginImportCalendarEvent(env plugin.Env, ctx plugin.ActionContext) (any, error) {
	respond := func(result map[string]any) (any, error) {
		return ctx.DefaultResponse(result, nil), nil
	}

	fail := func(message string) (any, error) {
		return respond(map[string]any{"success": false, "error": message})
	}

	request := requestFromActions(ctx)

	if !envBool(env, "allow_invites", true) {
		return fail(msg(env, request, "ERROR_INVITES_DISABLED", nil, "Calendar invites are disabled"))
	}

	if nil == request || nil == request.current {
		return fail(msg(env, request, "ERROR_NOT_LOGGED_IN", nil, "Not logged in"))
	}

	config := calendarConfigFor(env, request)
	if nil == config {
		return fail(msg(env, request, "ERROR_NOT_CONFIGURED", nil, "Calendar not configured"))
	}

	ics := phpString(ctx.GetParam("Ics", ""))
	if "" == phpTrim(ics) || !containsFold(ics, "BEGIN:VEVENT") {
		return fail(msg(env, request, "ERROR_ICS_INVALID", nil, "Invalid calendar invite"))
	}

	invite := parseInvite(ics)
	uid := inviteProp(invite, "UID", "")
	if "" == uid {
		uid = phpUniqidEntropy("invite-") + "@" + sha1Rand(config.User)
	}

	ics = prepareImportIcs(ics, uid, request.current.Email())

	password, usable, err := decryptedPassword(request, config)
	if nil != err {
		return fail(err.Error())
	}
	if !usable {
		return fail(msg(env, request, "ERROR_NO_ENCRYPTION_KEY", nil, "Cannot access encryption key"))
	}

	calendarID := phpString(ctx.GetParam("CalendarId", defaultCalendarID))
	eventURL := calendarUrl(config, calendarID) + "/" + rawURLEncode(uid) + ".ics"

	// A per-occurrence update (RECURRENCE-ID) must be merged into the existing
	// series resource instead of overwriting the whole series.
	if recurrenceID := inviteProp(invite, "RECURRENCE-ID", ""); "" != recurrenceID {
		if current := p.makeCalDAVRequest(eventURL, "GET", config.User, password, ""); 200 == current.Code && containsFold(current.Body, "BEGIN:VEVENT") {
			ics = mergeRecurrenceOverride(current.Body, ics)
		}
	}

	result := p.makeCalDAVRequest(
		eventURL,
		"PUT",
		config.User,
		password,
		ics,
		"Content-Type: text/calendar; charset=utf-8",
	)

	if 201 == result.Code || 204 == result.Code || 200 == result.Code {
		return respond(map[string]any{
			"success":    true,
			"uid":        uid,
			"calendarId": calendarID,
		})
	}

	return fail(caldavError(env, request, result.Code))
}

// doPluginRespondToEvent is CaldavPlugin::DoRespondToEvent(): send an iTIP REPLY
// to the organizer and, when the event has been added to a calendar, update its
// PARTSTAT.
func (p *Plugin) doPluginRespondToEvent(env plugin.Env, ctx plugin.ActionContext) (any, error) {
	respond := func(result map[string]any) (any, error) {
		return ctx.DefaultResponse(result, nil), nil
	}

	fail := func(message string) (any, error) {
		return respond(map[string]any{"success": false, "error": message})
	}

	request := requestFromActions(ctx)

	if !envBool(env, "allow_invites", true) {
		return fail(msg(env, request, "ERROR_INVITES_DISABLED", nil, "Calendar invites are disabled"))
	}

	if nil == request || nil == request.current {
		return fail(msg(env, request, "ERROR_NOT_LOGGED_IN", nil, "Not logged in"))
	}

	response := strings.ToUpper(phpString(ctx.GetParam("Response", "")))
	if "ACCEPTED" != response && "TENTATIVE" != response && "DECLINED" != response {
		return fail(msg(env, request, "ERROR_INVALID_RESPONSE", nil, "Invalid response"))
	}

	ics := phpString(ctx.GetParam("Ics", ""))
	if "" == phpTrim(ics) || !containsFold(ics, "BEGIN:VEVENT") {
		return fail(msg(env, request, "ERROR_ICS_INVALID", nil, "Invalid calendar invite"))
	}

	invite := parseInvite(ics)
	uid := inviteProp(invite, "UID", "")
	organizer := inviteMailAddress(inviteProp(invite, "ORGANIZER", ""))
	summary := inviteProp(invite, "SUMMARY", "")
	sequence := inviteProp(invite, "SEQUENCE", "")
	recurrenceID := phpTrim(phpString(ctx.GetParam("RecurrenceId", inviteProp(invite, "RECURRENCE-ID", ""))))

	if "" == organizer {
		return fail(msg(env, request, "ERROR_NO_ORGANIZER", nil, "No organizer to reply to"))
	}

	// Prefer the exact attendee address that matches this account (if any).
	email := request.current.Email()
	for _, property := range invite.Properties["ATTENDEE"] {
		if candidate := inviteMailAddress(property.Value); "" != candidate && strings.EqualFold(candidate, email) {
			email = candidate
			break
		}
	}

	replyICS := buildReplyIcs(uid, organizer, email, response, summary, sequence, recurrenceID)

	if err := p.sendInviteReply(env, request, request.current, organizer, email, summary, response, replyICS); nil != err {
		return fail(err.Error())
	}

	// Update PARTSTAT on the stored event when we know where it lives.
	calendarID := phpString(ctx.GetParam("CalendarId", ""))
	eventUID := phpString(ctx.GetParam("Uid", uid))
	if "" != calendarID && "" != eventUID {
		p.updateEventPartstat(env, request, calendarID, eventUID, email, response, recurrenceID)
	}

	return respond(map[string]any{"success": true, "response": response})
}

// doPluginRemoveCalendarEvent is CaldavPlugin::DoRemoveCalendarEvent(): remove an
// event from a calendar, either as a whole series or as a single occurrence
// (excluded through EXDATE).
func (p *Plugin) doPluginRemoveCalendarEvent(env plugin.Env, ctx plugin.ActionContext) (any, error) {
	respond := func(result map[string]any) (any, error) {
		return ctx.DefaultResponse(result, nil), nil
	}

	fail := func(message string) (any, error) {
		return respond(map[string]any{"success": false, "error": message})
	}

	request := requestFromActions(ctx)
	if nil == request || nil == request.current {
		return fail(msg(env, request, "ERROR_NOT_LOGGED_IN", nil, "Not logged in"))
	}

	config := calendarConfigFor(env, request)
	if nil == config {
		return fail(msg(env, request, "ERROR_NOT_CONFIGURED", nil, "Calendar not configured"))
	}

	eventID := phpString(ctx.GetParam("EventId", ""))
	calendarID := phpString(ctx.GetParam("CalendarId", defaultCalendarID))
	eventURLParam := phpString(ctx.GetParam("EventUrl", ""))
	recurrenceID := phpTrim(phpString(ctx.GetParam("RecurrenceId", "")))
	mode := strings.ToLower(phpTrim(phpString(ctx.GetParam("Mode", "series"))))

	if "" == eventID {
		return fail(msg(env, request, "ERROR_EVENT_ID_REQUIRED", nil, "Event ID required"))
	}

	password, usable, err := decryptedPassword(request, config)
	if nil != err {
		return fail(err.Error())
	}
	if !usable {
		return fail(msg(env, request, "ERROR_NO_ENCRYPTION_KEY", nil, "Cannot access encryption key"))
	}

	eventURL := resolveEventUrl(config, eventURLParam)
	if "" == eventURL {
		eventURL = calendarUrl(config, calendarID) + "/" + rawURLEncode(eventID) + ".ics"
	}

	if "occurrence" == mode && "" != recurrenceID {
		current := p.makeCalDAVRequest(eventURL, "GET", config.User, password, "")
		if 200 != current.Code || phpEmpty(current.Body) {
			return fail(caldavError(env, request, current.Code))
		}

		updated := addExdateToSeries(current.Body, recurrenceID)
		result := p.makeCalDAVRequest(
			eventURL,
			"PUT",
			config.User,
			password,
			updated,
			"Content-Type: text/calendar; charset=utf-8",
		)

		if 200 == result.Code || 201 == result.Code || 204 == result.Code {
			return respond(map[string]any{"success": true, "mode": "occurrence"})
		}
		return fail(caldavError(env, request, result.Code))
	}

	result := p.makeCalDAVRequest(eventURL, "DELETE", config.User, password, "")
	if 200 == result.Code || 204 == result.Code || 404 == result.Code {
		return respond(map[string]any{"success": true, "mode": "series"})
	}

	return fail(caldavError(env, request, result.Code))
}

// updateEventPartstat is CaldavPlugin::updateEventPartstat(): a best-effort
// update of the local attendee PARTSTAT on a stored event.
//
// When recurrenceID is set only that RECURRENCE-ID override is updated, else the
// master VEVENT. Every failure is a false result (the reply e-mail is the
// important part of the action).
func (p *Plugin) updateEventPartstat(
	env plugin.Env,
	request *request,
	calendarID, uid, email, partstat, recurrenceID string,
) bool {
	config := calendarConfigFor(env, request)
	if nil == config {
		return false
	}

	password, usable, err := decryptedPassword(request, config)
	if nil != err || !usable {
		return false
	}

	eventURL := calendarUrl(config, calendarID) + "/" + rawURLEncode(uid) + ".ics"

	result := p.makeCalDAVRequest(eventURL, "GET", config.User, password, "")
	if 200 != result.Code || phpEmpty(result.Body) {
		return false
	}

	ics := result.Body
	if !containsFold(ics, "BEGIN:VEVENT") {
		return false
	}

	// A null target updates the master VEVENT (the RECURRENCE-ID branch is only
	// entered for an override).
	target := ""
	hasTarget := false
	if "" != recurrenceID {
		target = parseICalDate(recurrenceID, "")
		hasTarget = true
	}

	out := []string{}
	updated := false
	inEvent := false
	inTarget := false

	for _, unfolded := range unfoldIcs(ics) {
		line := trimmedLine(unfolded)

		if strings.EqualFold(line, "BEGIN:VEVENT") {
			inEvent = true
			inTarget = false
			out = append(out, line)
			continue
		}
		if strings.EqualFold(line, "END:VEVENT") {
			inEvent = false
			inTarget = false
			out = append(out, line)
			continue
		}

		if inEvent {
			trimmed := strings.TrimLeft(line, phpTrimCutset)
			position := strings.IndexByte(trimmed, ':')
			key := ""
			if 0 <= position {
				key = strings.ToUpper(phpStrtok(trimmed[:position], ";"))
			}
			switch key {
			case "RECURRENCE-ID":
				inTarget = hasTarget && parseICalDate(phpTrim(trimmed[position+1:]), "") == target
				out = append(out, line)
				continue
			case "UID":
				if !hasTarget {
					inTarget = true
					out = append(out, line)
					continue
				}
			}
		}

		if inTarget && hasPrefixFold(line, "ATTENDEE") && containsFold(line, email) {
			if invitePartstatPattern.MatchString(line) {
				line = invitePartstatPattern.ReplaceAllString(line, "PARTSTAT="+partstat)
			} else if position := strings.IndexByte(line, ':'); 0 <= position {
				line = line[:position] + ";PARTSTAT=" + partstat + line[position:]
			}
			updated = true
		}

		out = append(out, line)
	}

	if !updated {
		return false
	}

	put := p.makeCalDAVRequest(
		eventURL,
		"PUT",
		config.User,
		password,
		strings.Join(out, "\r\n")+"\r\n",
		"Content-Type: text/calendar; charset=utf-8",
	)

	return 200 == put.Code || 201 == put.Code || 204 == put.Code
}
