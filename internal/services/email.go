package services

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"devmanuals/internal/models"
)

// EmailService sends transactional receipts and download links via the Resend API,
// with a stdout/log fallback when RESEND_API_KEY is not configured.
type EmailService struct {
	apiKey     string
	fromEmail  string
	baseURL    string
	httpClient *http.Client
	logger     *slog.Logger
}

// NewEmailService constructs an EmailService instance.
func NewEmailService(apiKey, fromEmail, baseURL string, logger *slog.Logger) *EmailService {
	if logger == nil {
		logger = slog.Default()
	}
	return &EmailService{
		apiKey:    strings.TrimSpace(apiKey),
		fromEmail: fromEmail,
		baseURL:   strings.TrimRight(baseURL, "/"),
		httpClient: &http.Client{
			Timeout: 12 * time.Second,
		},
		logger: logger,
	}
}

type resendPayload struct {
	From    string   `json:"from"`
	To      []string `json:"to"`
	Subject string   `json:"subject"`
	HTML    string   `json:"html"`
	Text    string   `json:"text"`
}

// SendOrderLinks delivers download links after payment or via self-service resend.
func (e *EmailService) SendOrderLinks(
	ctx context.Context,
	toEmail, buyerName, reference, productTitle string,
	amountKobo int64,
	links []models.DownloadLink,
	isResend bool,
) error {
	subject := fmt.Sprintf("Your DevManuals download links (%s)", reference)
	if isResend {
		subject = fmt.Sprintf("Fresh DevManuals download links (%s)", reference)
	}

	htmlBody := buildDownloadEmailHTML(buyerName, reference, productTitle, amountKobo, links, isResend)
	textBody := buildDownloadEmailText(buyerName, reference, productTitle, amountKobo, links, isResend)

	if e.apiKey == "" {
		e.logger.Info("RESEND_API_KEY not set; logging transactional email to console",
			"to", toEmail,
			"subject", subject,
			"reference", reference,
			"is_resend", isResend,
			"link_count", len(links),
		)
		fmt.Printf("\n=== DEVMANUALS EMAIL (CONSOLE FALLBACK) ===\nTo: %s\nFrom: %s\nSubject: %s\n\n%s\n===========================================\n\n",
			toEmail, e.fromEmail, subject, textBody)
		return nil
	}

	bodyBytes, err := json.Marshal(resendPayload{
		From:    e.fromEmail,
		To:      []string{toEmail},
		Subject: subject,
		HTML:    htmlBody,
		Text:    textBody,
	})
	if err != nil {
		return fmt.Errorf("marshal resend payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.baseURL+"/emails", bytes.NewReader(bodyBytes))
	if err != nil {
		return fmt.Errorf("create resend request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+e.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := e.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("send resend email: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("resend API returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}

	e.logger.Info("transactional email sent via Resend",
		"to", toEmail,
		"reference", reference,
		"is_resend", isResend,
	)
	return nil
}

func buildDownloadEmailText(buyerName, reference, productTitle string, amountKobo int64, links []models.DownloadLink, isResend bool) string {
	var b strings.Builder
	greeting := "Hi"
	if strings.TrimSpace(buyerName) != "" {
		greeting = "Hi " + strings.TrimSpace(buyerName)
	}
	b.WriteString(greeting + ",\n\n")
	if isResend {
		b.WriteString("Here are your fresh download links for your DevManuals order.\n\n")
	} else {
		b.WriteString("Thank you for your purchase! Your DevManuals order is confirmed.\n\n")
	}
	b.WriteString(fmt.Sprintf("Order: %s\nReference: %s\nTotal Paid: %s\n\n", productTitle, reference, models.FormatNaira(amountKobo)))
	b.WriteString("Download links:\n")
	for _, l := range links {
		b.WriteString(fmt.Sprintf("- %s: %s (expires %s, up to %d downloads)\n",
			l.ProductTitle, l.URL, l.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC"), l.MaxDownloads))
	}
	b.WriteString("\nNeed fresh links later? Visit your bookstore's Resend Link page and enter your email and order reference.\n")
	b.WriteString("\n— DevManuals\n")
	return b.String()
}

func buildDownloadEmailHTML(buyerName, reference, productTitle string, amountKobo int64, links []models.DownloadLink, isResend bool) string {
	name := html.EscapeString(strings.TrimSpace(buyerName))
	if name == "" {
		name = "there"
	}
	title := html.EscapeString(productTitle)
	ref := html.EscapeString(reference)
	amount := html.EscapeString(models.FormatNaira(amountKobo))

	intro := "Your payment has been verified and your DRM-free PDF manuals are ready to download."
	heading := "Order confirmed"
	if isResend {
		heading = "Fresh download links"
		intro = "As requested, we generated fresh download links for your order."
	}

	var rows strings.Builder
	for _, l := range links {
		rows.WriteString(fmt.Sprintf(`
		<tr>
		  <td style="padding:14px 16px;border-bottom:1px solid #262626;">
		    <div style="font-size:15px;font-weight:600;color:#fafafa;">%s</div>
		    <div style="font-size:12px;color:#a1a1aa;margin-top:4px;">Expires %s &middot; %d downloads allowed</div>
		  </td>
		  <td style="padding:14px 16px;border-bottom:1px solid #262626;text-align:right;white-space:nowrap;">
		    <a href="%s" style="display:inline-block;background:#10b981;color:#052e16;text-decoration:none;font-size:13px;font-weight:600;padding:8px 14px;border-radius:6px;">Download PDF</a>
		  </td>
		</tr>`,
			html.EscapeString(l.ProductTitle),
			html.EscapeString(l.ExpiresAt.UTC().Format("02 Jan 2006 15:04 UTC")),
			l.MaxDownloads,
			html.EscapeString(l.URL),
		))
	}

	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"></head>
<body style="margin:0;padding:0;background:#0a0a0a;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;color:#e4e4e7;">
  <table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:#0a0a0a;padding:32px 16px;">
    <tr>
      <td align="center">
        <table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="max-width:600px;background:#121212;border:1px solid #262626;border-radius:12px;overflow:hidden;">
          <tr>
            <td style="padding:28px 32px;border-bottom:1px solid #262626;">
              <div style="font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:12px;letter-spacing:0.12em;color:#10b981;text-transform:uppercase;">DevManuals</div>
              <h1 style="margin:8px 0 0;font-size:24px;font-weight:700;color:#fafafa;">%s</h1>
              <p style="margin:10px 0 0;font-size:15px;line-height:1.5;color:#a1a1aa;">Hi %s, %s</p>
            </td>
          </tr>
          <tr>
            <td style="padding:20px 32px;background:#171717;border-bottom:1px solid #262626;">
              <table role="presentation" width="100%%" cellpadding="0" cellspacing="0">
                <tr>
                  <td style="font-size:13px;color:#a1a1aa;">Item</td>
                  <td style="font-size:13px;color:#fafafa;text-align:right;font-weight:600;">%s</td>
                </tr>
                <tr>
                  <td style="font-size:13px;color:#a1a1aa;padding-top:8px;">Reference</td>
                  <td style="font-size:13px;color:#fafafa;text-align:right;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;padding-top:8px;">%s</td>
                </tr>
                <tr>
                  <td style="font-size:13px;color:#a1a1aa;padding-top:8px;">Total Paid</td>
                  <td style="font-size:13px;color:#10b981;text-align:right;font-weight:600;padding-top:8px;">%s</td>
                </tr>
              </table>
            </td>
          </tr>
          <tr>
            <td style="padding:8px 16px;">
              <table role="presentation" width="100%%" cellpadding="0" cellspacing="0">
                %s
              </table>
            </td>
          </tr>
          <tr>
            <td style="padding:20px 32px;font-size:12px;line-height:1.5;color:#71717a;border-top:1px solid #262626;">
              Keep your reference <strong style="color:#a1a1aa;">%s</strong> handy. If a link ever expires, you can request a fresh one from our Resend Link page.
            </td>
          </tr>
        </table>
      </td>
    </tr>
  </table>
</body>
</html>`, heading, name, intro, title, ref, amount, rows.String(), ref)
}
