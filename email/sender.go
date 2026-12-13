package email

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	stdhtml "html"
	"log"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"net/smtp"
	"os"
	"regexp"
	"strings"
	"time"
)

var (
	smtpHost     string
	smtpPort     string
	smtpUser     string
	smtpPassword string
	fromEmail    string
	fromName     string
)

func init() {
	smtpHost = os.Getenv("SMTP_HOST")
	smtpPort = os.Getenv("SMTP_PORT")
	smtpUser = os.Getenv("SMTP_USER")
	smtpPassword = os.Getenv("SMTP_PASSWORD")
	fromEmail = os.Getenv("SMTP_FROM")
	fromName = os.Getenv("SMTP_FROM_NAME")
	if fromName == "" {
		fromName = "JudoQuiz"
	}

	if smtpHost == "" {
		smtpHost = "smtp.gmail.com"
	}
	if smtpPort == "" {
		smtpPort = "587"
	}
	if fromEmail == "" {
		fromEmail = smtpUser
	}
}

func GenerateToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func emailTemplate(title, content string) string {
	return fmt.Sprintf(`<!DOCTYPE html>
<html>
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1.0"></head>
<body style="margin:0;padding:0;background-color:#0f0f23;font-family:'Helvetica Neue',Arial,sans-serif;">
<table width="100%%" cellpadding="0" cellspacing="0" style="background-color:#0f0f23;padding:40px 20px;">
<tr><td align="center">
<table width="100%%" cellpadding="0" cellspacing="0" style="max-width:520px;background-color:#1a1a2e;border-radius:16px;border:1px solid rgba(255,255,255,0.1);overflow:hidden;">
<tr><td style="background:linear-gradient(135deg,#667eea 0%%,#764ba2 100%%);padding:30px;text-align:center;">
<h1 style="margin:0;color:#ffffff;font-size:22px;font-weight:700;letter-spacing:0.5px;">%s</h1>
</td></tr>
<tr><td style="padding:32px 32px 40px;">
%s
<p style="color:#555;font-size:12px;margin:32px 0 0;text-align:center;border-top:1px solid rgba(255,255,255,0.06);padding-top:20px;">
JudoQuiz &mdash; Judo Club Management
</p>
</td></tr>
</table>
</td></tr>
</table>
</body>
</html>`, title, content)
}

func button(label, href, color string) string {
	if color == "" {
		color = "#667eea"
	}
	return fmt.Sprintf(`<table width="100%%" cellpadding="0" cellspacing="0" style="margin:8px 0;"><tr><td align="center">
<a href="%s" style="display:inline-block;background:%s;color:#ffffff;text-decoration:none;padding:14px 32px;border-radius:10px;font-size:15px;font-weight:600;letter-spacing:0.3px;">%s</a>
</td></tr></table>`, href, color, label)
}

func text(s string) string {
	return fmt.Sprintf(`<p style="color:#cccccc;font-size:15px;line-height:1.6;margin:0 0 16px;">%s</p>`, s)
}

func smallText(s string) string {
	return fmt.Sprintf(`<p style="color:#888888;font-size:13px;line-height:1.5;margin:0 0 12px;">%s</p>`, s)
}

func SendVerificationLink(toEmail, link, purpose string) error {
	if smtpUser == "" || smtpPassword == "" {
		log.Printf("EMAIL NOT CONFIGURED - Verification link for %s (%s): %s", toEmail, purpose, link)
		return nil
	}

	var subject, html string

	switch purpose {
	case "register":
		subject = "Verify your email — JudoQuiz"
		html = emailTemplate("Welcome to JudoQuiz", ""+
			text("Thanks for signing up! Please verify your email address to get started.")+
			button("Verify Email", link, "")+
			smallText("This link expires in 24 hours.")+
			smallText("If you didn't create an account, you can safely ignore this email."),
		)
	default:
		subject = "Confirm password change — JudoQuiz"
		html = emailTemplate("Password Change", ""+
			text("You requested a password change for your JudoQuiz account.")+
			button("Confirm Change", link, "")+
			smallText("This link expires in 10 minutes.")+
			smallText("If you didn't request this, you can safely ignore this email."),
		)
	}

	return sendHTML(toEmail, subject, html)
}

func SendClubInvite(toEmail, clubName, acceptLink, denyLink string) error {
	subject := fmt.Sprintf("You're invited to join %s — JudoQuiz", clubName)
	html := emailTemplate(fmt.Sprintf("Join %s", clubName), ""+
		text(fmt.Sprintf("You've been invited to join <strong style=\"color:#fff;\">%s</strong> on JudoQuiz.", clubName))+
		text("Click below to accept or decline the invitation.")+
		button("Accept Invitation", acceptLink, "")+
		button("Decline", denyLink, "rgba(255,255,255,0.1)")+
		smallText("This invitation expires in 7 days."),
	)
	return sendHTML(toEmail, subject, html)
}

func SendAccountInvite(toEmail, coachName, clubName, link string) error {
	title := "You're Invited to JudoQuiz"
	fromLine := fmt.Sprintf("<strong style=\"color:#fff;\">%s</strong>", coachName)
	if clubName != "" {
		fromLine += fmt.Sprintf(" from <strong style=\"color:#fff;\">%s</strong>", clubName)
	}
	subject := "You're invited to join JudoQuiz"
	html := emailTemplate(title, ""+
		text(fmt.Sprintf("%s has invited you to join JudoQuiz.", fromLine))+
		text("Click below to set up your account and get started.")+
		button("Accept Invitation", link, "")+
		smallText("This invitation expires in 7 days.")+
		smallText("If you didn't expect this, you can safely ignore this email."),
	)
	return sendHTML(toEmail, subject, html)
}

// esc makes user-supplied text safe to place inside the HTML templates. Club
// names and notes come from a public sign-up form and are mailed to the admins
// as JudoQuiz, so they must not be able to inject markup or links.
func esc(s string) string { return stdhtml.EscapeString(s) }

// SendClubApplication tells a JudoQuiz admin that a club is waiting for review.
func SendClubApplication(toEmail, clubName, city, notes, applicantName, applicantEmail, reviewLink string) error {
	subject := "New club awaiting approval: " + clubName
	body := text(fmt.Sprintf("<strong style=\"color:#fff;\">%s</strong> would like to be listed on JudoQuiz.", esc(clubName)))
	details := fmt.Sprintf("Contact: %s (%s)", esc(applicantName), esc(applicantEmail))
	if city != "" {
		details += "<br>City: " + esc(city)
	}
	body += text(details)
	if notes != "" {
		body += text("They wrote: " + esc(notes))
	}
	body += button("Review application", reviewLink, "") +
		smallText("The club stays hidden until you approve it. Its coach can already use it privately: add students, events and competitions.")
	return sendHTML(toEmail, subject, emailTemplate("Club awaiting approval", body))
}

// SendClubDecision tells the applicant how their club application went.
// accountLink is only used for an approval.
func SendClubDecision(toEmail, clubName string, approved bool, accountLink string) error {
	if approved {
		subject := fmt.Sprintf("%s is approved — JudoQuiz", clubName)
		body := text(fmt.Sprintf("Good news: <strong style=\"color:#fff;\">%s</strong> has been approved on JudoQuiz.", esc(clubName))) +
			text("The club is now public: people can find it in the club list and ask to join, and your TV slideshow link works. Everything you have already added stays as it is.") +
			button("Open your club", accountLink, "")
		return sendHTML(toEmail, subject, emailTemplate("Your club is approved", body))
	}
	subject := "Your club on JudoQuiz"
	body := text(fmt.Sprintf("We haven't approved <strong style=\"color:#fff;\">%s</strong> for the public club list on JudoQuiz.", esc(clubName))) +
		text("The club stays private: it isn't listed, people can't join it from the club list and its TV slideshow link doesn't open. You can keep using it for your own students and events. If you think this is a mistake, just reply to this email.")
	return sendHTML(toEmail, subject, emailTemplate("About your club", body))
}

func SendNotification(toEmail, subject, body string) error {
	html := emailTemplate("JudoQuiz Notification", text(body))
	return sendHTML(toEmail, subject, html)
}

func SendEmail(toEmail, subject, body string) error {
	if smtpUser == "" || smtpPassword == "" {
		log.Printf("EMAIL NOT CONFIGURED - To: %s, Subject: %s", toEmail, subject)
		return nil
	}

	msg := fmt.Sprintf(
		"From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s",
		fromEmail, toEmail, subject, body,
	)

	auth := smtp.PlainAuth("", smtpUser, smtpPassword, smtpHost)
	addr := smtpHost + ":" + smtpPort

	if err := smtp.SendMail(addr, auth, fromEmail, []string{toEmail}, []byte(msg)); err != nil {
		log.Printf("Failed to send email to %s: %v", toEmail, err)
		return fmt.Errorf("failed to send email")
	}

	log.Printf("Email sent to %s: %s", toEmail, subject)
	return nil
}

var (
	reHead  = regexp.MustCompile(`(?is)<head>.*?</head>`)
	reLink  = regexp.MustCompile(`(?is)<a\s[^>]*href="([^"]+)"[^>]*>(.*?)</a>`)
	reBreak = regexp.MustCompile(`(?i)</(p|h1|tr|table)>|<br\s*/?>`)
	reTag   = regexp.MustCompile(`(?s)<[^>]*>`)
	reBlank = regexp.MustCompile(`\n{3,}`)

	// Only the entities the templates use. html.UnescapeString would also
	// rewrite things like "&copy=" inside a URL.
	entities = strings.NewReplacer(
		"&mdash;", "—", "&amp;", "&", "&nbsp;", " ",
		// What html.EscapeString emits, for user-supplied club names and notes.
		"&lt;", "<", "&gt;", ">", "&#34;", `"`, "&#39;", "'",
	)
)

// plainText derives a readable text/plain body from the HTML template. Links
// are kept as "label: url" so the message stays usable without HTML.
func plainText(h string) string {
	s := reHead.ReplaceAllString(h, "")
	s = reLink.ReplaceAllString(s, "${2}: ${1}")
	s = reBreak.ReplaceAllString(s, "\n")
	s = reTag.ReplaceAllString(s, "")
	s = entities.Replace(s)

	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(l)
	}
	s = reBlank.ReplaceAllString(strings.Join(lines, "\n"), "\n\n")
	return strings.TrimSpace(s) + "\n"
}

func writePart(b *bytes.Buffer, boundary, contentType, body string) {
	fmt.Fprintf(b, "--%s\r\nContent-Type: %s; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n", boundary, contentType)
	w := quotedprintable.NewWriter(b)
	w.Write([]byte(body))
	w.Close()
	b.WriteString("\r\n")
}

// buildMessage assembles a multipart/alternative message (text + HTML) with
// the headers spam filters expect: encoded Subject, Date, Message-ID and a
// named From. The previous HTML-only message with a raw UTF-8 subject and no
// Date/Message-ID was landing in Outlook's junk folder.
func buildMessage(toEmail, subject, htmlBody string) []byte {
	domain := "localhost"
	if i := strings.LastIndex(fromEmail, "@"); i >= 0 && i < len(fromEmail)-1 {
		domain = fromEmail[i+1:]
	}
	boundary := "jq-" + GenerateToken()[:24]

	var b bytes.Buffer
	header := func(k, v string) { fmt.Fprintf(&b, "%s: %s\r\n", k, v) }
	header("From", (&mail.Address{Name: fromName, Address: fromEmail}).String())
	header("To", (&mail.Address{Address: toEmail}).String())
	header("Subject", mime.QEncoding.Encode("utf-8", subject))
	header("Date", time.Now().Format(time.RFC1123Z))
	header("Message-ID", fmt.Sprintf("<%s@%s>", GenerateToken()[:32], domain))
	header("MIME-Version", "1.0")
	header("Auto-Submitted", "auto-generated")
	header("Content-Type", fmt.Sprintf(`multipart/alternative; boundary="%s"`, boundary))
	b.WriteString("\r\n")

	writePart(&b, boundary, "text/plain", plainText(htmlBody))
	writePart(&b, boundary, "text/html", htmlBody)
	fmt.Fprintf(&b, "--%s--\r\n", boundary)
	return b.Bytes()
}

func sendHTML(toEmail, subject, html string) error {
	if smtpUser == "" || smtpPassword == "" {
		log.Printf("EMAIL NOT CONFIGURED - To: %s, Subject: %s", toEmail, subject)
		return nil
	}

	msg := buildMessage(toEmail, subject, html)

	auth := smtp.PlainAuth("", smtpUser, smtpPassword, smtpHost)
	addr := smtpHost + ":" + smtpPort

	if err := smtp.SendMail(addr, auth, fromEmail, []string{toEmail}, msg); err != nil {
		log.Printf("Failed to send email to %s: %v", toEmail, err)
		return fmt.Errorf("failed to send email")
	}

	log.Printf("Email sent to %s: %s", toEmail, subject)
	return nil
}
