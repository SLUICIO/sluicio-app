// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package alerting

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/pkg/mail"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/envctx"
)

// The built-in notifiers register themselves at package init. Adding a
// channel type means implementing Notifier + Register()ing it here —
// no switch to edit. SMTP (email) is the standard/default channel.
func init() {
	Register(emailNotifier{})
	Register(webhookNotifier{})
	Register(slackNotifier{})
	Register(pagerdutyNotifier{})
}

// deliver renders a job into a channel-agnostic Message and hands it to
// the notifier registered for the channel's kind. A non-2xx / transport
// error propagates so the worker can retry. Returns the rendered
// Message too so the caller can record exactly what was sent (delivery
// history).
func deliver(ctx context.Context, client *http.Client, job DeliveryJob) (Message, error) {
	env, company := DeploymentContext(ctx)
	msg := messageFromJob(ctx, job, ProductName(ctx), env, company)
	n, ok := notifierFor(job.Channel.Kind)
	if !ok {
		return msg, fmt.Errorf("no notifier registered for channel kind %q", job.Channel.Kind)
	}
	return msg, n.Send(ctx, client, msg)
}

// deploymentContext, when wired, returns the cell's environment label and
// the org/company name. They're woven into every notification's subject +
// body (and exposed as {{.environment}} / {{.company}} to custom templates)
// so a recipient instantly sees which deployment and company an alert is
// from. Injected at startup (SetDeploymentContextResolver) so this package
// stays free of the settings + identity stores.
var deploymentContext func(ctx context.Context) (env, company string)

// SetDeploymentContextResolver wires the environment + company provider.
func SetDeploymentContextResolver(f func(ctx context.Context) (env, company string)) {
	deploymentContext = f
}

// DefaultProductName is what this deployment calls itself when nothing is
// branded — the counterpart of DEFAULT_PRODUCT_NAME in the frontend's
// useProductName, and the fallback whenever the resolver is unwired,
// unentitled or empty.
const DefaultProductName = "Sluicio"

// productName, when wired, returns the cell's wordmark.
//
// The white-label work (issue #29) reached the app shell and stopped at
// the door: a partner replaced the mark, and then their own users got
// alert emails headed "Sluicio", subject-lined "Sluicio prod — …", and
// buttoned "View in Sluicio". The one channel that leaves the building
// was the one still carrying our name.
//
// Injected at startup (SetProductNameResolver) so this package stays free
// of the settings store — the same shape as SetSystemMailResolver above.
// The resolver owns the white_label entitlement gate, because the READ is
// the only place that gate can live (see getBranding).
//
// Deliberately NOT applied to the X-Sluicio-Signature / X-Sluicio-Timestamp
// webhook headers, which docs/webhook-signing.md documents as a contract
// and receivers match on literally, nor to the Enterprise licence notices,
// which drop the vendor rather than rename it (see useProductName.ts).
var productName func(ctx context.Context) string

// SetProductNameResolver wires the wordmark provider.
func SetProductNameResolver(f func(ctx context.Context) string) {
	productName = f
}

// ProductName returns the cell's wordmark, or "Sluicio" when nothing is
// branded. Never empty: callers splice it straight into a subject line.
func ProductName(ctx context.Context) string {
	if productName == nil {
		return DefaultProductName
	}
	if n := strings.TrimSpace(productName(ctx)); n != "" {
		return n
	}
	return DefaultProductName
}

// DeploymentContext returns the wired environment + company, or two empty
// strings when no resolver is set (then the decorations are simply omitted).
func DeploymentContext(ctx context.Context) (env, company string) {
	if deploymentContext == nil {
		return "", ""
	}
	return deploymentContext(ctx)
}

// notifSubject builds the standard notification title:
//
//	{product} {env} - {core} - {company}
//
// with the env / company segments omitted when unknown. core is the
// state-prefixed one-line summary (e.g. "[FIRING] …"). product is the
// caller's ProductName(ctx); empty falls back to the default so a caller
// that forgets still ships a name rather than a leading space.
func NotifSubject(product, env, company, core string) string {
	head := strings.TrimSpace(product)
	if head == "" {
		head = DefaultProductName
	}
	if env = strings.TrimSpace(env); env != "" {
		head += " " + env
	}
	s := head + " - " + core
	if company = strings.TrimSpace(company); company != "" {
		s += " - " + company
	}
	return s
}

// contextHeader is the leading body line carrying the deployment context
// ("Environment: prod · Company: Acme"); empty when neither is known.
func ContextHeader(env, company string) string {
	parts := make([]string, 0, 2)
	if env = strings.TrimSpace(env); env != "" {
		parts = append(parts, "Environment: "+env)
	}
	if company = strings.TrimSpace(company); company != "" {
		parts = append(parts, "Company: "+company)
	}
	return strings.Join(parts, " · ")
}

// messageFromJob builds the rendered Message for a job. When the owning
// rule has a title/body template, it's rendered against the firing
// context; otherwise we fall back to the built-in summary so behaviour
// is unchanged for rules without a custom template. A malformed
// template also falls back (renderTemplate returns ok=false) — a bad
// template must never block delivery.
func messageFromJob(ctx context.Context, job DeliveryJob, product, env, company string) Message {
	// Deep link straight to where the recipient can act on this alert, so
	// they can click through from the notification. Empty when no public
	// base URL is configured.
	link := ""
	if job.AlertInstanceID != uuid.Nil {
		link = Link(alertLinkPath(job))
	}

	// Legacy flat map for the back-compat Go text/template path.
	data := templateData(job)
	if link != "" {
		data["link"] = link
	}
	data["environment"] = env
	data["company"] = company
	data["product"] = product

	// Rich context: core facts from the job + live enrichment (service /
	// integration / metadata) resolved at delivery time.
	actx := contextFromJob(job, product, env, company, link)
	enr := resolveEnrichment(ctx, job)
	actx.Service, actx.Integration, actx.Exception = enr.Service, enr.Integration, enr.Exception
	if enr.Message != nil {
		actx.Message = enr.Message
	}
	if actx.Message != nil && actx.Message.TraceID != "" && actx.Message.Link == "" {
		actx.Message.Link = traceLink(actx.Message.TraceID, job)
	}
	if enr.Check != nil {
		actx.Check = enr.Check
	}
	// A check not read per environment learns the environment from the
	// message it is about, when there is one.
	if actx.Alert.Environment == "" && enr.Alert.Environment != "" {
		actx.Alert.Environment = enr.Alert.Environment
	}
	content := job.Content
	legacyTmpl := job.BodyTemplate != "" || job.TitleTemplate != ""

	// Plaintext body + subject — the back-compat default, and the plaintext
	// fallback part of an HTML email.
	body := job.Summary
	if job.BodyTemplate != "" {
		if rendered, ok := renderTemplate(job.BodyTemplate, data); ok {
			body = rendered
		}
	} else if header := ContextHeader(env, company); header != "" {
		body = header + "\n\n" + body
	}
	subject := NotifSubject(product, env, company, stateSubject(job.State, job.Summary))
	if job.TitleTemplate != "" {
		if rendered, ok := renderTemplate(job.TitleTemplate, data); ok {
			subject = rendered
		}
	}
	// Where the alert is and what the message carried, under the
	// summary: what Slack and PagerDuty show when no template is set.
	if job.BodyTemplate == "" {
		if facts := actx.factLines(); len(facts) > 0 {
			body += "\n" + strings.Join(facts, "\n")
		}
	}
	if link != "" && !strings.Contains(body, link) {
		body = withLink(body, product, link)
	}

	msg := Message{
		State:    job.State,
		Severity: Severity(job.Labels["severity"]),
		Subject:  subject,
		Body:     body,
		Labels:   labelsWithLink(job.Labels, link),
		Config:   job.Channel.Config,
	}

	// Channel-kind enrichment: HTML Liquid email + canonical webhook JSON.
	switch job.Channel.Kind {
	case ChannelEmail:
		// Render the Liquid HTML email unless the rule carries a legacy Go
		// text/template (whose author chose plaintext). A bad template falls
		// back to the plaintext body via renderLiquid's ok=false.
		parts := actx.emailParts(ctx, job, content, legacyTmpl, msg.Subject, msg.Body)
		msg.Subject = parts.Subject
		msg.BodyHTML = parts.HTML
	case ChannelSlack:
		// Ladder-resolved Slack template (rule inline → team → org). No
		// template anywhere = leave SlackText empty — the notifier's
		// built-in line (icon + state prefix + summary) reproduces
		// today's output exactly. A failed render also falls through.
		if !legacyTmpl {
			if title, bodyT := effectiveSlackTemplate(ctx, job, content); bodyT != "" {
				b := actx.bindings(content)
				if rendered, ok := renderLiquid(bodyT, b); ok {
					text := rendered
					if title != "" {
						if t, ok := renderLiquid(title, b); ok && strings.TrimSpace(t) != "" {
							text = "*" + strings.TrimSpace(t) + "*\n" + text
						}
					}
					msg.SlackText = text
				}
			}
		}
	case ChannelWebhook:
		payload := actx.webhookPayload(content)
		// A custom body replaces the canonical payload outright: the
		// receiver dictated its schema, and wrapping their shape inside
		// ours would mean it never matched.
		//
		// A template that fails to render falls back to the canonical
		// payload rather than dropping the delivery. The receiver will
		// probably reject the shape, but a 400 in the delivery log is a
		// far better outcome than an alert that quietly went nowhere.
		if tmpl := strings.TrimSpace(job.Channel.Config["body_template"]); tmpl != "" &&
			strings.EqualFold(strings.TrimSpace(job.Channel.Config["format"]), FormatTemplate) {
			b := actx.bindings(content)
			// Only when asked for: resolving the email template ladder
			// reads the settings store, and most webhook bodies never
			// mention email.*. The reference scan is a pass over at most
			// 32 KB, against a database round trip per delivery.
			if TemplateReferencesEmail(tmpl) {
				b["email"] = actx.emailParts(ctx, job, content, legacyTmpl, msg.Subject, msg.Body).bindings()
			}
			if rendered, ok := RenderWebhookTemplate(tmpl, b); ok {
				msg.Payload = rendered
				return msg
			}
		}
		if isCloudEventsChannel(job.Channel.Config) {
			// Stable event id per (instance, state): at-least-once retries
			// and duplicate routes dedupe on it; firing and resolved stay
			// distinct events.
			id := uuid.NewString()
			if job.AlertInstanceID != uuid.Nil {
				id = job.AlertInstanceID.String() + "." + job.State
			}
			msg.Payload = cloudEventEnvelope(id, job.State, job.Labels["rule_id"], actx.SentAt, payload)
		} else {
			msg.Payload = payload
		}
	}
	return msg
}

// ── CloudEvents (opt-in webhook payload format) ──────────────────────
//
// config.format = "cloudevents" wraps the canonical payload in a
// CloudEvents 1.0 structured-mode envelope
// (application/cloudevents+json) so CE-aware routers — Azure Event
// Grid, EventBridge, Knative, Dapr, n8n — can consume Sluicio alerts
// without bespoke parsing. The default (empty format) stays the bare
// canonical JSON; existing receivers are untouched.

const (
	// FormatCloudEvents is the config.format value enabling the envelope.
	FormatCloudEvents = "cloudevents"
	// CloudEventsContentType is structured-mode CE over HTTP.
	CloudEventsContentType = "application/cloudevents+json"
)

func isCloudEventsChannel(config map[string]string) bool {
	return strings.EqualFold(strings.TrimSpace(config["format"]), FormatCloudEvents)
}

// cloudEventEnvelope wraps data in a CloudEvents 1.0 envelope. Event
// types follow reverse-DNS: com.sluicio.alert.fired / .resolved — the
// vocabulary future event families extend (see
// docs/outbound-events-design.md).
func cloudEventEnvelope(id, state, subject, sentAt string, data map[string]any) map[string]any {
	typ := "com.sluicio.alert.fired"
	if state == "resolved" {
		typ = "com.sluicio.alert.resolved"
	}
	return CloudEventEnvelope(id, typ, subject, sentAt, data)
}

// CloudEventEnvelope wraps data in a CloudEvents 1.0 structured-mode
// envelope for any com.sluicio.* event type. Exported for the event-
// subscriptions worker (eventsubs), which shares this vocabulary.
func CloudEventEnvelope(id, ceType, subject, occurredAt string, data map[string]any) map[string]any {
	source := Link("/")
	if source == "" {
		source = "urn:sluicio:cell"
	}
	ev := map[string]any{
		"specversion":     "1.0",
		"id":              id,
		"source":          source,
		"type":            ceType,
		"time":            occurredAt,
		"datacontenttype": "application/json",
		"data":            data,
	}
	if subject != "" {
		ev["subject"] = subject
	}
	return ev
}

// PostJSONSigned posts a JSON body to a webhook destination with the
// optional HMAC signing headers (docs/webhook-signing.md). Exported for
// the event-subscriptions worker so events reuse the exact webhook
// delivery contract alerts have.
func PostJSONSigned(ctx context.Context, client *http.Client, url string, body any, secret, contentType string) error {
	return postJSON(ctx, client, url, body, secret, contentType)
}

// contextFromJob assembles the core AlertContext from the firing job (its
// denormalised labels + state/summary) plus the deployment context + deep
// link. The heavy Service/Integration/Check enrichment is overlaid by the
// resolver in messageFromJob; the Check basics (metric/value/threshold) come
// from the fire-time labels so "what failed and by how much" is always present.
func contextFromJob(job DeliveryJob, product, env, company, link string) *AlertContext {
	c := &AlertContext{
		Alert: AlertFacts{
			State:      job.State,
			Severity:   job.Labels["severity"],
			Summary:    job.Summary,
			StartedAt:  job.Labels["started_at"],
			Link:       link,
			StateEmoji: stateEmoji(job.State, Severity(job.Labels["severity"])),
		},
		Rule: RuleFacts{
			Name:    job.Labels["rule_name"],
			Signal:  job.RuleSignal,
			Kind:    job.RuleKind,
			Runbook: job.RuleRunbook,
		},
		Org:    OrgFacts{Company: company, Environment: env, Product: product},
		SentAt: time.Now().UTC().Format(time.RFC3339),
	}
	// The telemetry environment a per-environment instance is about
	// (#40), not the cell's own (org.environment).
	if e, ok := job.Labels[EnvironmentLabel]; ok {
		c.Alert.Environment = envctx.Display(e)
	}
	// A trace-completion firing is about the one trace it names.
	if t := job.Labels["trace_id"]; t != "" && job.Labels["rule_kind"] == "trace_completion" {
		c.Message = &MessageFacts{TraceID: t}
	}
	if m := job.Labels["metric"]; m != "" || job.Labels["value"] != "" || job.Labels["threshold"] != "" {
		c.Check = &CheckFacts{
			Name:      job.Labels["rule_name"],
			Metric:    job.Labels["metric"],
			Value:     job.Labels["value"],
			Threshold: job.Labels["threshold"],
			Window:    job.Labels["window"],
		}
	}
	return c
}

// labelsWithLink returns job labels with the deep link added (a copy when a
// link is present, the original otherwise).
func labelsWithLink(labels map[string]string, link string) map[string]string {
	if link == "" {
		return labels
	}
	out := make(map[string]string, len(labels)+1)
	for k, v := range labels {
		out[k] = v
	}
	out["link"] = link
	return out
}

// alertLinkPath picks the in-app destination for a firing alert's deep
// link. A failed-trace rule ("N errors on …") points at the Errors page
// for its scope — the integration's Errors view when bound to one, else
// the global errors overview — so a recipient lands where they can review
// and acknowledge the errors. Every other rule points at the alert itself
// on the Alerts page.
func alertLinkPath(job DeliveryJob) string {
	// Every destination carries ?instance=<alert-instance-id>: the target
	// page resolves it, pulses the matching row, and scrolls it into view
	// (frontend lib/useInstanceHighlight) — so the recipient lands on the
	// exact alert that paged them, not just the right page.
	instance := "instance=" + job.AlertInstanceID.String()
	// And the environment the alert is about, which a reader whose app
	// shows another one would otherwise not find it in (#49).
	if env, ok := job.Labels[EnvironmentLabel]; ok {
		instance += "&env=" + url.QueryEscape(envctx.ToParam(env))
	}
	if job.RuleSignal == SignalTraceError && job.RuleKind == TraceErrorSpecKind {
		if job.IntegrationID != nil {
			return "/integrations/" + job.IntegrationID.String() + "/errors?" + instance
		}
		return "/stuck?" + instance
	}
	return "/alerts?" + instance
}

// templateData is the variable map exposed to a rule's title/body
// templates: every denormalised label (rule_name, metric, value,
// threshold, severity, …) plus the firing state and the built-in
// summary, so a template can reference {{.summary}} as a base and
// decorate around it.
func templateData(job DeliveryJob) map[string]string {
	data := make(map[string]string, len(job.Labels)+2)
	for k, v := range job.Labels {
		data[k] = v
	}
	data["state"] = job.State
	data["summary"] = job.Summary
	return data
}

// renderTemplate executes a Go text/template against data. Returns
// (rendered, true) on success; (\"\", false) on a parse or execution
// error so the caller can fall back. Missingkey=zero keeps an
// unknown {{.foo}} as an empty string rather than erroring — a typo
// in a user template degrades gracefully instead of dropping the
// notification.
func renderTemplate(tmpl string, data map[string]string) (string, bool) {
	t, err := template.New("notif").Option("missingkey=zero").Parse(tmpl)
	if err != nil {
		return "", false
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return "", false
	}
	return buf.String(), true
}

// ValidateTemplate parses tmpl and returns a non-nil error if it isn't
// a syntactically valid Go text/template. The empty string is valid
// (means "no template"). Used by the API to reject a malformed
// title/body template at create/update time, rather than silently
// falling back at delivery.
func ValidateTemplate(tmpl string) error {
	if tmpl == "" {
		return nil
	}
	_, err := template.New("notif").Option("missingkey=zero").Parse(tmpl)
	return err
}

// stateSubject prefixes a one-line body with the firing/resolved state
// so a glance at an inbox / title conveys what happened. Used as the
// default subject when a rule has no custom title template.
func stateSubject(state, body string) string {
	prefix := "RESOLVED"
	if state == "firing" {
		prefix = "FIRING"
	}
	return fmt.Sprintf("[%s] %s", prefix, firstLine(body))
}

// firstLine returns the first line of s, so a multi-line body still
// yields a sensible single-line subject. Cuts at either CR or LF — a
// lone \r would otherwise survive into header contexts.
func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return s[:i]
	}
	return s
}

// headerSafe strips CR/LF from a value destined for an RFC 822 header
// line. Subjects and addresses are assembled from user-controlled text
// (rule names, channel config) — without this, a crafted value could
// inject extra headers (Bcc:, a second Subject:, …) into the message.
func headerSafe(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
}

// DeliverTest sends a one-off sample notification to a channel so an
// operator can confirm the destination works before wiring it to a
// rule. Bypasses the job queue; uses a short timeout. Any delivery
// error (bad SMTP creds, unreachable webhook, …) is returned so the
// caller can surface it.
func DeliverTest(ctx context.Context, ch NotificationChannel) error {
	job := DeliveryJob{
		Channel: ch,
		State:   "firing",
		Summary: fmt.Sprintf("Test notification from %s (channel %q)", ProductName(ctx), ch.Name),
		Labels:  map[string]string{"severity": "info", "source": "test"},
	}
	client := &http.Client{Timeout: 15 * time.Second}
	_, err := deliver(ctx, client, job)
	return err
}

// ── email (SMTP) — the standard/default channel ──────────────────────

// systemMailDefaults, when wired, returns the org's system SMTP settings as
// channel-config keys (smtp_host/smtp_port/from/username/password). Email
// channels inherit these unless they set their own. Injected at startup
// (SetSystemMailResolver) so this package stays free of the settings store.
var systemMailDefaults func(ctx context.Context) map[string]string

// SetSystemMailResolver wires the system SMTP provider used as the default
// transport for email channels that don't carry their own server config.
func SetSystemMailResolver(f func(ctx context.Context) map[string]string) {
	systemMailDefaults = f
}

// managed marks an instance run by a platform on behalf of someone else.
// Set once at startup; false is a self-hosted install.
var managed bool

// SetManaged marks this instance as platform-run, which makes the mail
// transport the platform's rather than the channel's.
func SetManaged(v bool) { managed = v }

// emailDisabled turns email off for the whole instance
// (SLUICIO_EMAIL_DISABLED). Set once at startup.
var emailDisabled bool

// SetEmailDisabled turns email off: an email channel refuses to send
// rather than reaching for any server, its own or the instance's.
func SetEmailDisabled(v bool) { emailDisabled = v }

// ErrEmailDisabled is what an email send returns on an instance with email
// turned off.
var ErrEmailDisabled = errors.New("email is turned off on this instance")

// channelTransportKeys are the email-channel keys that choose a SERVER
// rather than a destination. On a managed instance they are refused at the
// API and ignored here; everywhere else they are the per-channel override
// that has always existed.
var channelTransportKeys = []string{"smtp_host", "smtp_port", "from", "from_name", "username", "password"}

// ChannelTransportKeys is channelTransportKeys for the API layer, so the
// list of keys to refuse on write and the list to ignore on send are one
// list rather than two that can drift apart.
func ChannelTransportKeys() []string { return slices.Clone(channelTransportKeys) }

// effectiveMailConfig overlays a channel's email config on top of the
// system SMTP defaults: every key the channel sets (non-empty) wins; the
// rest fall back to system settings. With no resolver wired, the channel
// config is used as-is (legacy self-contained behaviour).
//
// On a managed instance the overlay does not happen. The transport is the
// platform's, so a channel chooses WHERE its mail goes and nothing about
// how it gets there. The API refuses those keys on write; ignoring them
// here as well means a channel that carries them from before the instance
// became managed cannot quietly keep using its own server. That holds with
// no resolver wired too, rather than only because cell-api wires one.
func effectiveMailConfig(ctx context.Context, channel map[string]string) map[string]string {
	if systemMailDefaults == nil && !managed {
		return channel
	}
	var merged map[string]string
	if systemMailDefaults != nil {
		merged = systemMailDefaults(ctx)
	}
	if merged == nil {
		merged = map[string]string{}
	}
	for k, v := range channel {
		if strings.TrimSpace(v) == "" {
			continue
		}
		if managed && slices.Contains(channelTransportKeys, k) {
			continue
		}
		merged[k] = v
	}
	return merged
}

type emailNotifier struct{}

func (emailNotifier) Kind() string { return ChannelEmail }

// Send delivers an email over SMTP. Config keys: to (required,
// comma-separated recipients); smtp_host, smtp_port (default 587), from,
// username + password are OPTIONAL — when omitted they fall back to the
// org's system SMTP settings (Settings → System email), so a channel can
// just say "send to these addresses". A channel that sets its own keys
// overrides the system defaults per key. STARTTLS is used when the server
// advertises it; implicit-TLS (465) isn't supported.
//
// The transport is pkg/mail's, not net/smtp's. smtp.SendMail has no
// timeout of any kind: an SMTP server that accepts the connection and
// then says nothing held this call open for ever, and with it the
// delivery worker that was waiting on it - so one unreachable mail host
// stalled alert delivery for every channel, including the webhooks that
// had nothing to do with email. pkg/mail already bounded both the dial
// and the whole conversation for transactional mail; this now shares it.
func (emailNotifier) Send(ctx context.Context, _ *http.Client, msg Message) error {
	// Checked before any config is read: with email off, no server is
	// used, whichever one the channel or the instance names.
	if emailDisabled {
		return ErrEmailDisabled
	}
	cfg := effectiveMailConfig(ctx, msg.Config)
	host := strings.TrimSpace(cfg["smtp_host"])
	if host == "" {
		return fmt.Errorf("email channel has no SMTP host — set one on the channel or configure Settings → System email")
	}
	from := strings.TrimSpace(cfg["from"])
	to := splitRecipients(cfg["to"])
	if from == "" || len(to) == 0 {
		return fmt.Errorf("email channel needs a from address (channel or system) and at least one to recipient")
	}
	// multipart/alternative (plaintext + HTML) when an HTML body was rendered;
	// plain text/plain otherwise (legacy + fallback).
	var raw []byte
	if strings.TrimSpace(msg.BodyHTML) != "" {
		raw = emailMessageMultipart(from, to, msg.Subject, msg.Body, msg.BodyHTML)
	} else {
		raw = emailMessage(from, to, msg.Subject, msg.Body)
	}
	if err := mail.SendRaw(ctx, mail.Config{
		Host:     host,
		Port:     strings.TrimSpace(cfg["smtp_port"]),
		Username: strings.TrimSpace(cfg["username"]),
		Password: cfg["password"],
		From:     from,
	}, to, raw); err != nil {
		return fmt.Errorf("smtp send: %w", err)
	}
	return nil
}

// emailMessage builds a minimal RFC 822 text/plain message.
func emailMessage(from string, to []string, subject, body string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "From: %s\r\n", headerSafe(from))
	fmt.Fprintf(&b, "To: %s\r\n", headerSafe(strings.Join(to, ", ")))
	fmt.Fprintf(&b, "Subject: %s\r\n", headerSafe(subject))
	fmt.Fprintf(&b, "Date: %s\r\n", time.Now().UTC().Format(time.RFC1123Z))
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	b.WriteString("\r\n")
	b.WriteString(body)
	b.WriteString("\r\n")
	return b.Bytes()
}

// emailMessageMultipart builds a multipart/alternative RFC 822 message with a
// text/plain part (fallback for non-HTML clients) and a text/html part.
func emailMessageMultipart(from string, to []string, subject, text, html string) []byte {
	const boundary = "----=_sluicio_alt_b0undary_2f8a"
	var b bytes.Buffer
	fmt.Fprintf(&b, "From: %s\r\n", headerSafe(from))
	fmt.Fprintf(&b, "To: %s\r\n", headerSafe(strings.Join(to, ", ")))
	fmt.Fprintf(&b, "Subject: %s\r\n", headerSafe(subject))
	fmt.Fprintf(&b, "Date: %s\r\n", time.Now().UTC().Format(time.RFC1123Z))
	b.WriteString("MIME-Version: 1.0\r\n")
	fmt.Fprintf(&b, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n\r\n", boundary)
	fmt.Fprintf(&b, "--%s\r\n", boundary)
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n\r\n")
	b.WriteString(text)
	b.WriteString("\r\n")
	fmt.Fprintf(&b, "--%s\r\n", boundary)
	b.WriteString("Content-Type: text/html; charset=utf-8\r\n\r\n")
	b.WriteString(html)
	b.WriteString("\r\n")
	fmt.Fprintf(&b, "--%s--\r\n", boundary)
	return b.Bytes()
}

// splitRecipients parses a comma-separated recipient list.
func splitRecipients(raw string) []string {
	out := make([]string, 0)
	for _, p := range strings.Split(raw, ",") {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// ── webhook (generic JSON) ───────────────────────────────────────────

type webhookNotifier struct{}

func (webhookNotifier) Kind() string { return ChannelWebhook }

func (webhookNotifier) Send(ctx context.Context, client *http.Client, msg Message) error {
	// The canonical, content-toggled payload when one was assembled
	// (messageFromJob for webhook channels); else the legacy fixed shape so
	// untouched rules / one-off sends are unchanged.
	body := msg.Payload
	if body == nil {
		body = map[string]any{
			"state":   msg.State,
			"subject": msg.Subject,
			"summary": msg.Body,
			"labels":  msg.Labels,
			"sent_at": time.Now().UTC().Format(time.RFC3339),
			"source":  "sluicio",
		}
	}
	contentType := ""
	if isCloudEventsChannel(msg.Config) {
		contentType = CloudEventsContentType
		// Payload-less sends (the error notifier, one-off broadcasts)
		// bypass messageFromJob's envelope — wrap here so a CE channel
		// NEVER receives a bare payload. Alert-path payloads arrive
		// already wrapped (stable instance-derived id); detect by the
		// required specversion attribute.
		if body["specversion"] == nil {
			body = cloudEventEnvelope(uuid.NewString(), msg.State, "", time.Now().UTC().Format(time.RFC3339), body)
		}
	}
	// Opt-in request signing (config.secret): HMAC-SHA256 over
	// "<unix-ts>.<raw body>" so the receiver can verify BOTH that the
	// payload is authentic/untampered and that it isn't a replay
	// (reject stale timestamps). Deliberately custom headers, not
	// Authorization — that slot belongs to the receiver's own auth and
	// gets consumed by their middleware. See docs/webhook-signing.md.
	// config.auth_header is the receiver's own Authorization value, sent
	// verbatim: "Bearer <token>", "Basic <b64>", an API key scheme, or
	// whatever their docs say. Sluicio does not parse it — a channel that
	// only accepts "Bearer" would exclude every receiver that names its
	// scheme something else.
	return postJSON(ctx, client, msg.Config["url"], body, strings.TrimSpace(msg.Config["secret"]), contentType,
		map[string]string{"Authorization": strings.TrimSpace(msg.Config["auth_header"])})
}

// ── slack (incoming webhook) ─────────────────────────────────────────

type slackNotifier struct{}

func (slackNotifier) Kind() string { return ChannelSlack }

func (slackNotifier) Send(ctx context.Context, client *http.Client, msg Message) error {
	// A ladder-resolved template owns the whole line; the built-in
	// default below reproduces the pre-template output exactly.
	if msg.SlackText != "" {
		return postJSON(ctx, client, msg.Config["url"],
			map[string]any{"text": msg.SlackText}, "", "")
	}
	icon := stateEmoji(msg.State, msg.Severity)
	prefix := "RESOLVED"
	if msg.State == "firing" {
		prefix = "FIRING"
	}
	return postJSON(ctx, client, msg.Config["url"],
		map[string]any{"text": fmt.Sprintf("%s *[%s]* %s", icon, prefix, msg.Body)}, "", "")
}

// stateEmoji maps state+severity to the Slack colon code — shared by the
// built-in Slack line and the alert.state_emoji template variable.
func stateEmoji(state string, sev Severity) string {
	if state != "firing" {
		return ":large_green_circle:"
	}
	switch sev {
	case SeverityCritical:
		return ":red_circle:"
	case SeverityWarning:
		return ":large_yellow_circle:"
	default:
		return ":large_blue_circle:"
	}
}

// ── pagerduty (Events API v2) ────────────────────────────────────────

type pagerdutyNotifier struct{}

func (pagerdutyNotifier) Kind() string { return ChannelPagerDuty }

// pagerdutyEventsURL is the default Events API v2 endpoint (US service
// region). EU-region accounts must use events.eu.pagerduty.com — set the
// channel's optional config.events_url for that (also what tests point
// at a local sink).
const pagerdutyEventsURL = "https://events.pagerduty.com/v2/enqueue"

func (pagerdutyNotifier) Send(ctx context.Context, client *http.Client, msg Message) error {
	action := "resolve"
	if msg.State == "firing" {
		action = "trigger"
	}
	sev := "warning"
	switch msg.Severity {
	case SeverityCritical:
		sev = "critical"
	case SeverityInfo:
		sev = "info"
	}
	dedup := msg.Labels["rule_id"]
	if dedup == "" {
		dedup = msg.Body
	}
	// PagerDuty rejects dedup_keys over 255 chars; the body fallback can
	// exceed that. Truncation keeps the key stable for identical bodies.
	if len(dedup) > 255 {
		dedup = dedup[:255]
	}
	url := strings.TrimSpace(msg.Config["events_url"])
	if url == "" {
		url = pagerdutyEventsURL
	}
	return postJSON(ctx, client, url, map[string]any{
		"routing_key":  msg.Config["routing_key"],
		"event_action": action,
		"dedup_key":    dedup,
		"payload": map[string]any{
			"summary":   msg.Body,
			"severity":  sev,
			"source":    "sluicio",
			"component": msg.Labels["metric"],
		},
	}, "", "")
}

// ── shared HTTP POST ─────────────────────────────────────────────────

// Signature headers for opt-in webhook signing. The signature covers
// "<timestamp>.<body>" — the timestamp binding is what gives receivers
// replay protection on top of integrity/authenticity. The scheme is
// pinned by tests: changing it breaks every receiver's verification.
const (
	SignatureHeader = "X-Sluicio-Signature"
	TimestampHeader = "X-Sluicio-Timestamp"
)

// signBody computes the "sha256=<hex>" signature value for ts + "." + body.
func signBody(secret string, ts string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts))
	mac.Write([]byte("."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// postJSON POSTs a JSON body; when secret is non-empty the request is
// signed (SignatureHeader + TimestampHeader). Slack/PagerDuty pass ""
// — their platforms carry authenticity in the URL / routing key.
// contentType overrides the default application/json (CloudEvents
// structured mode); signing covers the raw body either way.
func postJSON(ctx context.Context, client *http.Client, url string, body any, secret, contentType string, extra ...map[string]string) error {
	if url == "" {
		return fmt.Errorf("channel has no destination URL")
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		return err
	}
	if contentType == "" {
		contentType = "application/json"
	}
	req.Header.Set("Content-Type", contentType)
	// Receiver-supplied headers, set BEFORE the signing headers so a
	// channel cannot overwrite the signature it is meant to carry.
	for _, hs := range extra {
		for k, v := range hs {
			if k = strings.TrimSpace(k); k != "" && strings.TrimSpace(v) != "" {
				req.Header.Set(k, v)
			}
		}
	}
	if secret != "" {
		ts := fmt.Sprintf("%d", time.Now().Unix())
		req.Header.Set(TimestampHeader, ts)
		req.Header.Set(SignatureHeader, signBody(secret, ts, buf))
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return fmt.Errorf("delivery returned %s: %s", resp.Status, string(snippet))
	}
	return nil
}
