package entry

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/smtp"
	"net/textproto"
	"net/url"
	"strings"
	"time"
)

// CodeMail is the text of a sign-in mail. Every entry sends the same words.
func CodeMail(appName, code string) (subject, body string) {
	if appName == "" {
		appName = "Native Shell Cloud"
	}
	return appName + " 登录验证码 " + code,
		"你的登录验证码是 " + code + "，10 分钟内有效。如果不是你本人操作，请忽略这封邮件。"
}

// SMTPMailer sends sign-in codes through the mail server of rawURL:
//
//	smtp://user:password@host:587   STARTTLS when the server offers it
//	smtps://user:password@host:465  TLS from the first byte
//
// The user part may be left out for a server that asks for none. A password
// is sent only over TLS, or to a server on this machine.
func SMTPMailer(rawURL, from, appName string) (Mailer, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "smtp" && u.Scheme != "smtps") || u.Hostname() == "" {
		return nil, errors.New("the SMTP URL must look like smtp://user:password@host:587 or smtps://user:password@host:465")
	}
	if !emailRe.MatchString(from) {
		return nil, fmt.Errorf("mail sender %q is not an email address", from)
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"smtp": "587", "smtps": "465"}[u.Scheme]
	}
	host, addr := u.Hostname(), net.JoinHostPort(u.Hostname(), port)
	return func(ctx context.Context, to, code string) error {
		d := net.Dialer{Timeout: 10 * time.Second}
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return err
		}
		conn.SetDeadline(time.Now().Add(20 * time.Second))
		secure := u.Scheme == "smtps"
		if secure {
			conn = tls.Client(conn, &tls.Config{ServerName: host})
		}
		c, err := smtp.NewClient(conn, host)
		if err != nil {
			conn.Close()
			return err
		}
		defer c.Close()
		if ok, _ := c.Extension("STARTTLS"); ok && !secure {
			if err := c.StartTLS(&tls.Config{ServerName: host}); err != nil {
				return err
			}
			secure = true
		}
		if u.User != nil {
			ip := net.ParseIP(host)
			isLocal := host == "localhost" || (ip != nil && ip.IsLoopback())
			if !secure && !isLocal {
				return errors.New("the mail server offers no TLS; the password was not sent")
			}
			pw, _ := u.User.Password()
			// net/smtp's own check refuses a password without TLS except to localhost.
			if err := c.Auth(smtp.PlainAuth("", u.User.Username(), pw, host)); err != nil {
				return err
			}
		}
		subject, body := CodeMail(appName, code)
		name := appName
		if name == "" {
			name = "Native Shell Cloud"
		}
		msg := strings.Join([]string{
			"From: " + mime.QEncoding.Encode("utf-8", name) + " <" + from + ">",
			"To: <" + to + ">",
			"Subject: " + mime.QEncoding.Encode("utf-8", subject),
			"Date: " + time.Now().UTC().Format(time.RFC1123Z),
			"MIME-Version: 1.0",
			"Content-Type: text/plain; charset=utf-8",
			"Content-Transfer-Encoding: 8bit",
			"", body, "",
		}, "\r\n")
		if err := c.Mail(from); err != nil {
			return err
		}
		if err := c.Rcpt(to); err != nil {
			// 5.1.x is about the address (RFC 3463); anything else, such as a
			// relay that is refused, would meet every address.
			var te *textproto.Error
			if errors.As(err, &te) && te.Code/100 == 5 && strings.HasPrefix(te.Msg, "5.1.") {
				return errors.Join(ErrRecipient, err)
			}
			return err
		}
		w, err := c.Data()
		if err != nil {
			return err
		}
		if _, err := w.Write([]byte(msg)); err != nil {
			return err
		}
		if err := w.Close(); err != nil {
			return err
		}
		return c.Quit()
	}, nil
}
