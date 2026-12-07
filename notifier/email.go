package notifier

import (
	"bytes"
	"fmt"
	"html/template"
	"net/smtp"
	"strings"
	"time"

	"ewu-portal/backend/config"
	"ewu-portal/backend/scraper"
)

const emailTemplate = `<!DOCTYPE html>
<html>
<head>
<meta charset="utf-8">
<style>
  body { font-family: 'Segoe UI', Arial, sans-serif; background: #0f1117; color: #e2e8f0; margin: 0; padding: 0; }
  .container { max-width: 600px; margin: 30px auto; background: linear-gradient(135deg, #1a1f2e, #161b27); border-radius: 16px; overflow: hidden; border: 1px solid rgba(79,142,247,0.3); }
  .header { background: linear-gradient(135deg, #4F8EF7, #7C3AED); padding: 30px; text-align: center; }
  .header h1 { margin: 0; color: #fff; font-size: 24px; font-weight: 700; }
  .header p { margin: 8px 0 0; color: rgba(255,255,255,0.85); font-size: 14px; }
  .badge { display: inline-block; background: #00D68F; color: #0f1117; padding: 4px 14px; border-radius: 20px; font-weight: 700; font-size: 13px; margin-top: 10px; }
  .body { padding: 30px; }
  .course-card { background: rgba(79,142,247,0.08); border: 1px solid rgba(79,142,247,0.25); border-radius: 12px; padding: 20px; margin-bottom: 20px; }
  .course-title { font-size: 22px; font-weight: 700; color: #4F8EF7; margin: 0 0 4px; }
  .course-code { font-size: 14px; color: #94a3b8; margin: 0 0 16px; }
  .info-row { display: flex; justify-content: space-between; padding: 8px 0; border-bottom: 1px solid rgba(255,255,255,0.06); }
  .info-row:last-child { border-bottom: none; }
  .info-label { color: #94a3b8; font-size: 13px; }
  .info-value { color: #e2e8f0; font-weight: 600; font-size: 13px; }
  .seat-highlight { color: #00D68F !important; font-size: 16px !important; font-weight: 800 !important; }
  .cta { text-align: center; padding: 20px 0 0; }
  .cta a { display: inline-block; background: linear-gradient(135deg, #4F8EF7, #7C3AED); color: #fff; text-decoration: none; padding: 14px 32px; border-radius: 30px; font-weight: 700; font-size: 15px; }
  .footer { text-align: center; padding: 20px; color: #475569; font-size: 12px; border-top: 1px solid rgba(255,255,255,0.06); }
  .urgency { background: linear-gradient(135deg, rgba(0,214,143,0.15), rgba(0,214,143,0.05)); border: 1px solid rgba(0,214,143,0.3); border-radius: 10px; padding: 14px 18px; margin-bottom: 20px; font-size: 14px; color: #00D68F; font-weight: 600; }
</style>
</head>
<body>
<div class="container">
  <div class="header">
    <h1>🎓 Seat Available!</h1>
    <p>A seat just opened in your watched course</p>
    <span class="badge">⚡ Act Fast!</span>
  </div>
  <div class="body">
    <div class="urgency">
      ⏰ This alert was triggered at {{.SentAt}} — Register immediately during Add/Drop!
    </div>
    <div class="course-card">
      <div class="course-title">{{.CourseName}}</div>
      <div class="course-code">{{.CourseCode}} • Section {{.SectionName}}</div>
      <div class="info-row">
        <span class="info-label">🪑 Available Seats</span>
        <span class="info-value seat-highlight">{{.SeatsAvailable}} seat(s) open</span>
      </div>
      <div class="info-row">
        <span class="info-label">📊 Capacity</span>
        <span class="info-value">{{.SeatsTaken}} / {{.SeatsCap}} taken</span>
      </div>
      <div class="info-row">
        <span class="info-label">👨‍🏫 Faculty</span>
        <span class="info-value">{{.Faculty}}</span>
      </div>
      <div class="info-row">
        <span class="info-label">⏱ Timing</span>
        <span class="info-value">{{.Timing}}</span>
      </div>
      <div class="info-row">
        <span class="info-label">🏫 Room</span>
        <span class="info-value">{{.Room}}</span>
      </div>
      <div class="info-row">
        <span class="info-label">🏛 Department</span>
        <span class="info-value">{{.Department}}</span>
      </div>
      <div class="info-row">
        <span class="info-label">📅 Semester</span>
        <span class="info-value">{{.SemesterName}}</span>
      </div>
    </div>
    <div class="cta">
      <a href="https://portal.ewubd.edu/Home/Advising">🚀 Go to EWU Portal Now</a>
    </div>
  </div>
  <div class="footer">
    EWU Seat Tracker • Automated alert sent at {{.SentAt}}<br>
    You're watching {{.CourseCode}} Section {{.SectionName}}
  </div>
</div>
</body>
</html>`

// AlertData holds the data for an email alert.
type AlertData struct {
	CourseCode     string
	CourseName     string
	SectionName    string
	SeatsAvailable int
	SeatsTaken     int
	SeatsCap       int
	Faculty        string
	Timing         string
	Room           string
	Department     string
	SemesterName   string
	SentAt         string
}

// SendSeatAlert sends a beautiful HTML email notification about a seat opening.
func SendSeatAlert(toEmail string, course *scraper.Course) error {
	seatsAvailable := course.SeatCapacity - course.SeatTaken

	data := AlertData{
		CourseCode:     course.CourseCode,
		CourseName:     course.CourseName,
		SectionName:    course.SectionName,
		SeatsAvailable: seatsAvailable,
		SeatsTaken:     course.SeatTaken,
		SeatsCap:       course.SeatCapacity,
		Faculty:        course.ShortName,
		Timing:         course.TimeSlotName,
		Room:           course.RoomCode,
		Department:     course.DedicateDepartmentName,
		SemesterName:   course.SemesterName,
		SentAt:         time.Now().Format("Jan 02, 2006 3:04 PM"),
	}

	// Render HTML template
	tmpl, err := template.New("email").Parse(emailTemplate)
	if err != nil {
		return fmt.Errorf("template parse error: %w", err)
	}

	var htmlBuf bytes.Buffer
	if err := tmpl.Execute(&htmlBuf, data); err != nil {
		return fmt.Errorf("template execute error: %w", err)
	}

	subject := fmt.Sprintf("🚨 Seat Open: %s Section %s — %d seat(s) available!", course.CourseCode, course.SectionName, seatsAvailable)

	return sendEmail(toEmail, subject, htmlBuf.String())
}

// sendEmail sends an HTML email via Gmail SMTP.
func sendEmail(to, subject, htmlBody string) error {
	cfg := config.App

	auth := smtp.PlainAuth("", cfg.SMTPUser, cfg.SMTPPass, cfg.SMTPHost)

	// Build MIME message
	header := make(map[string]string)
	header["From"] = fmt.Sprintf("EWU Seat Tracker <%s>", cfg.SMTPUser)
	header["To"] = to
	header["Subject"] = subject
	header["MIME-Version"] = "1.0"
	header["Content-Type"] = "text/html; charset=UTF-8"

	var msg strings.Builder
	for k, v := range header {
		msg.WriteString(k + ": " + v + "\r\n")
	}
	msg.WriteString("\r\n")
	msg.WriteString(htmlBody)

	addr := fmt.Sprintf("%s:%d", cfg.SMTPHost, cfg.SMTPPort)
	return smtp.SendMail(addr, auth, cfg.SMTPUser, []string{to}, []byte(msg.String()))
}
