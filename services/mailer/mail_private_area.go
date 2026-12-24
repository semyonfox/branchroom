// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mailer

import (
	"html"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/translation"
	sender_service "gitea.dev/services/mailer/sender"
)

// composePrivateAreaMessages says only that something needs attention, because mail leaves the server
// and stays readable after someone lost access.
func composePrivateAreaMessages(lang, link string, recipients []*user_model.User) []*sender_service.Message {
	locale := translation.NewLocale(lang)
	subject := locale.TrString("mail.private_item.subject")
	body := "<p>" + html.EscapeString(locale.TrString("mail.private_item.text")) + `</p><p><a href="` + html.EscapeString(link) + `">` + html.EscapeString(locale.TrString("mail.private_item.open")) + "</a></p>"
	msgs := make([]*sender_service.Message, 0, len(recipients))
	for _, recipient := range recipients {
		msg := sender_service.NewMessageFrom(recipient.Email, setting.AppName, setting.MailService.FromEmail, subject, body)
		msg.Info = "private item"
		msgs = append(msgs, msg)
	}
	return msgs
}

// SendPrivateItemMail tells people about a private item outside the usual issue mail.
func SendPrivateItemMail(link string, recipients []*user_model.User) {
	if setting.MailService == nil {
		return
	}
	for _, recipient := range recipients {
		if recipient.IsMailable() && recipient.EmailNotificationsPreference != user_model.EmailNotificationsDisabled {
			SendAsync(composePrivateAreaMessages(recipient.Language, link, []*user_model.User{recipient})...)
		}
	}
}
