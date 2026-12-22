package mail

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/lynjsx/lyn-go/internal/activity"
)

// What Lyn Studio's Sent Mail page shows: one entry for each time a message was handed to a transport, also when that
// failed. Kept in development only, in files (see internal/activity), because mail is mostly sent by `lyn queue:work`.

type keptKey struct{}

// send hands msg to m. The mailers of this package keep what they send themselves: only they know a message that was
// refused before the mail server had it. For another Mailer it is done here, unless it used one of them.
func send(ctx context.Context, m Mailer, msg Message) error {
	if ctx == nil {
		ctx = context.Background()
	}
	kept := false
	err := m.Send(context.WithValue(ctx, keptKey{}, &kept), msg)
	if !kept && !ofThisPackage(m) {
		keep(ctx, msg, transportName(m), "sent", nil, err)
	}
	return err
}

func ofThisPackage(m Mailer) bool {
	switch m.(type) {
	case *MemoryMailer, *LogMailer, *SMTPMailer, *HTTPAPIMailer:
		return true
	}
	return false
}

// skipKept says that this message isn't to be kept.
func skipKept(ctx context.Context) {
	if ctx != nil {
		if kept, _ := ctx.Value(keptKey{}).(*bool); kept != nil {
			*kept = true
		}
	}
}

// transportName is the name of the app's own mailer in Studio: its type's, or custom when that has none.
func transportName(m Mailer) string {
	t := reflect.TypeOf(m)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Name() == "" {
		return "custom"
	}
	return t.Name()
}

// keep notes for Studio that msg was handed to transport, with status when that went well. headers are those of the
// message that was built, or nil where none was. It never fails and never changes the delivery.
func keep(ctx context.Context, msg Message, transport, status string, headers []activity.Header, sendErr error) {
	skipKept(ctx)
	store := activity.Keeping()
	if store == nil {
		return
	}
	defer func() { _ = recover() }() // the mail is on its way all the same
	kept := activity.Mail{
		From: &msg.From, ReplyTo: &msg.ReplyTo, To: msg.To, CC: msg.CC, BCC: msg.BCC, Subject: msg.Subject,
		Transport: transport, Status: status, Text: &msg.Text, HTML: &msg.HTML, Headers: headers,
	}
	if sendErr != nil {
		why := sendErr.Error()
		kept.Status, kept.Error = "failed", &why
	}
	if headers == nil {
		for name, value := range msg.Headers {
			kept.Headers = append(kept.Headers, activity.Header{Name: name, Value: value})
		}
		slices.SortFunc(kept.Headers, func(a, b activity.Header) int { return strings.Compare(a.Name, b.Name) })
	}
	for _, a := range msg.Attachments {
		size := len(a.Data)
		kept.Attachments = append(kept.Attachments, activity.Attachment{Name: a.Filename, Type: &a.ContentType, Bytes: &size})
	}
	store.AddMail(kept, time.Now())
}
