package caldav

// The iTIP transport of the plugin: the port of CaldavPlugin::sendCalendarMail()
// and sendInviteReply() (plugins/caldav/index.php lines 2930–3020).
//
// PHP builds the multipart MIME document by hand and hands it to
// MailSo\Smtp\SmtpClient, which Account::SmtpConnectAndLogin() configured. The
// byte layout is the contract (a receiving client stores the calendar part by
// its "method" parameter), so the header order, the quoted parameters and the
// 76 character base64 chunking are reproduced as they are.
//
// Deliberate deviations from the PHP plugin (kept small and documented):
//
//   - `new SmtpClient()` plus Account::SmtpConnectAndLogin() becomes the
//     smtpclient.Sender, which performs the same connect/login/MAIL FROM/RCPT
//     TO/DATA/QUIT sequence and runs the smtp.* hooks;
//   - SMTP.usePhpMail has no Go equivalent (PHP's mail() is a local MTA
//     handoff); smtpclient reports it as KindUnsupported, so the action counts
//     the recipient as failed and reports ERROR_SEND_INVITATIONS;
//   - the Message-ID/Date/boundary values are generated at send time like PHP
//     generates them, so they are not part of any golden comparison.

import (
	"encoding/base64"
	"strings"
	"time"

	"github.com/xi0/snappymail/go-backend/internal/account"
	"github.com/xi0/snappymail/go-backend/internal/mime"
	"github.com/xi0/snappymail/go-backend/internal/plugin"
	"github.com/xi0/snappymail/go-backend/internal/smtpclient"
)

// MailTransport delivers one raw MIME message through the SMTP settings of the
// account: Account::SmtpConnectAndLogin() plus MailFrom/Rcpt/Data/Disconnect.
type MailTransport interface {
	Send(target *account.Account, from string, recipients []string, data []byte) error
}

// smtpTransport is the production MailTransport (internal/smtpclient).
type smtpTransport struct{}

// Send is the MailSo\Smtp\SmtpClient sequence of sendCalendarMail().
//
// smtpclient.Sender also maps the UsePhpMail setting to KindUnsupported and
// selects the SMTP password (falling back to the IMAP one), exactly like
// Account::SmtpConnectAndLogin().
func (smtpTransport) Send(target *account.Account, from string, recipients []string, data []byte) error {
	sender := smtpclient.NewSender(nil, nil, false)
	return sender.Send(target, from, recipients, nil, data, false, false)
}

// mailer is the transport of the plugin: Plugin.Mail when a test set one,
// else the SMTP sender.
func (p *Plugin) mailer() MailTransport {
	if nil != p && nil != p.Mail {
		return p.Mail
	}
	return smtpTransport{}
}

// sendCalendarMail is CaldavPlugin::sendCalendarMail(): an iTIP REQUEST/REPLY
// as a multipart/mixed e-mail with a text/calendar attachment.
func (p *Plugin) sendCalendarMail(
	target *account.Account,
	to, from, fromName, subject, body, method, ics, fileName string,
) error {
	method = strings.ToUpper(method)
	fileName = strings.NewReplacer(`"`, "", "\r", "", "\n", "").Replace(fileName)

	boundary := "mailbux-caldav-" + sha1Rand("boundary")
	const eol = "\r\n"

	if "" == strings.TrimSpace(fromName) {
		fromName = from
	}

	headers := []string{
		"From: " + mime.EncodeHeaderValue(fromName) + " <" + from + ">",
		"To: <" + to + ">",
		"Subject: " + mime.EncodeHeaderValue(subject),
		"Date: " + gmdateRFC2822(),
		"Message-ID: <" + sha1Rand(from+time.Now().String()) + "@mailbux>",
		"MIME-Version: 1.0",
		`Content-Type: multipart/mixed; boundary="` + boundary + `"`,
	}

	var raw strings.Builder
	raw.WriteString(strings.Join(headers, eol) + eol + eol)
	raw.WriteString("--" + boundary + eol)
	raw.WriteString(`Content-Type: text/plain; charset="utf-8"` + eol)
	raw.WriteString("Content-Transfer-Encoding: 8bit" + eol + eol)
	raw.WriteString(crlfLines(phpTrim(body)) + eol)
	raw.WriteString("--" + boundary + eol)
	raw.WriteString(`Content-Type: text/calendar; charset="utf-8"; method=` + method + `; name="` + fileName + `"` + eol)
	raw.WriteString(`Content-Disposition: attachment; filename="` + fileName + `"` + eol)
	raw.WriteString("Content-Transfer-Encoding: base64" + eol + eol)
	raw.WriteString(chunkSplit(base64.StdEncoding.EncodeToString([]byte(ics)), 76, eol))
	raw.WriteString("--" + boundary + "--" + eol)

	return p.mailer().Send(target, from, []string{to}, []byte(raw.String()))
}

// sendInviteReply is CaldavPlugin::sendInviteReply(): the iTIP REPLY to the
// organizer with a localized status line.
func (p *Plugin) sendInviteReply(
	env plugin.Env,
	request *request,
	target *account.Account,
	to, from, summary, response, replyICS string,
) error {
	statuses := map[string]string{
		"ACCEPTED":  msg(env, request, "REPLY_STATUS_ACCEPTED", nil, "Accepted"),
		"TENTATIVE": msg(env, request, "REPLY_STATUS_TENTATIVE", nil, "Tentative"),
		"DECLINED":  msg(env, request, "REPLY_STATUS_DECLINED", nil, "Declined"),
	}

	status, ok := statuses[response]
	if !ok || "" == status {
		status = response
	}

	subject := status
	body := ""
	if "" != summary {
		subject += ": " + summary
		body = ": " + summary
	}

	displayName := ""
	if nil != target {
		displayName = target.Name()
	}
	if "" == displayName {
		displayName = from
	}

	body = displayName + " - " + status + body

	return p.sendCalendarMail(target, to, from, displayName, subject, body, "REPLY", replyICS, "reply.ics")
}

/* ---------------------------------------------------------------- helpers */

// gmdateRFC2822 is gmdate('r').
func gmdateRFC2822() string {
	return time.Now().UTC().Format(time.RFC1123Z)
}

// crlfLines is preg_replace('/\r?\n/', "\r\n", $value): it normalises LF and
// CRLF but leaves a lone CR untouched, like the regular expression.
func crlfLines(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	return strings.ReplaceAll(value, "\n", "\r\n")
}

// chunkSplit is PHP's chunk_split($value, $length, $end): the value split into
// $length sized chunks, each terminated with $end (including the last one).
// An empty value stays empty.
func chunkSplit(value string, length int, end string) string {
	if "" == value || 1 > length {
		return ""
	}

	var builder strings.Builder
	for len(value) > length {
		builder.WriteString(value[:length])
		builder.WriteString(end)
		value = value[length:]
	}
	builder.WriteString(value)
	builder.WriteString(end)

	return builder.String()
}
