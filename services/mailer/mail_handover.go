// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mailer

import (
	"bytes"
	"context"
	"html/template"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/translation"
	sender_service "gitea.dev/services/mailer/sender"
)

const tplHandoverMail templates.TplName = "mail/user/handover"

// sendHandoverMail ignores notification preferences, someone's repositories depend on these mails
func sendHandoverMail(lang string, emails []string, link string, write func(locale translation.Locale) (subject string, lines []template.HTML, linkText string)) {
	if setting.MailService == nil || len(emails) == 0 {
		return
	}
	locale := translation.NewLocale(lang)
	subject, lines, linkText := write(locale)
	data := map[string]any{"locale": locale, "Subject": subject, "Lines": lines, "Link": link, "LinkText": linkText}
	var body bytes.Buffer
	if err := LoadedTemplates().BodyTemplates.ExecuteTemplate(&body, string(tplHandoverMail), data); err != nil {
		log.Error("sendHandoverMail: %v", err)
		return
	}
	for _, email := range emails {
		msg := sender_service.NewMessage(email, subject, body.String())
		msg.Info = "handover"
		SendAsync(msg)
	}
}

func sendHandoverMailTo(people []*user_model.User, link string, write func(locale translation.Locale) (string, []template.HTML, string)) {
	for _, u := range people {
		if u != nil && u.IsMailable() && !u.ProhibitLogin {
			sendHandoverMail(u.Language, []string{u.EmailTo()}, link, write)
		}
	}
}

func successorSettingsLink() string { return setting.AppURL + "user/settings/successor" }

func SendSuccessorNamed(owner, to *user_model.User, people []*user_model.User) {
	sendHandoverMailTo(people, successorSettingsLink(), func(locale translation.Locale) (string, []template.HTML, string) {
		return locale.TrString("mail.handover.named.subject", owner.Name, to.Name),
			[]template.HTML{locale.Tr("mail.handover.named.text", owner.Name, to.Name)}, locale.TrString("mail.handover.named.open")
	})
}

// SendClaimNotice goes to every confirmed address, also of an account that can't sign in any more
func SendClaimNotice(owner, to *user_model.User, emails []string, token string, ready timeutil.TimeStamp) {
	sendHandoverMail(owner.Language, emails, setting.AppURL+"user/handover/"+token, func(locale translation.Locale) (string, []template.HTML, string) {
		return locale.TrString("mail.handover.claim.subject", to.Name),
			[]template.HTML{
				locale.Tr("mail.handover.claim.text", to.Name, owner.Name, setting.AppName),
				locale.Tr("mail.handover.claim.stop"),
				locale.Tr("mail.handover.claim.wait", ready.FormatDate()),
			}, locale.TrString("mail.handover.claim.open")
	})
}

func SendClaimReady(owner, to *user_model.User, admins []*user_model.User) {
	sendHandoverMailTo(admins, setting.AppURL+"-/admin/handover", func(locale translation.Locale) (string, []template.HTML, string) {
		return locale.TrString("mail.handover.ready.subject", owner.Name),
			[]template.HTML{locale.Tr("mail.handover.ready.text", to.Name, owner.Name)}, locale.TrString("mail.handover.ready.open")
	})
}

func SendClaimEnded(owner, claimant *user_model.User, objected bool) {
	sendHandoverMailTo([]*user_model.User{claimant}, successorSettingsLink(), func(locale translation.Locale) (string, []template.HTML, string) {
		text := "mail.handover.ended.refused"
		if objected {
			text = "mail.handover.ended.objected"
		}
		return locale.TrString("mail.handover.ended.subject", owner.Name),
			[]template.HTML{locale.Tr(text, owner.Name)}, locale.TrString("mail.handover.named.open")
	})
}

func SendHandoverDone(ctx context.Context, owner, to, claimant *user_model.User, ownerEmails []string) {
	write := func(locale translation.Locale) (string, []template.HTML, string) {
		return locale.TrString("mail.handover.done.subject", owner.Name, to.Name),
			[]template.HTML{locale.Tr("mail.handover.done.text", owner.Name, to.Name)}, locale.TrString("mail.handover.done.open", to.Name)
	}
	sendHandoverMail(owner.Language, ownerEmails, to.HTMLURL(ctx), write)
	sendHandoverMailTo([]*user_model.User{claimant}, to.HTMLURL(ctx), write)
}
