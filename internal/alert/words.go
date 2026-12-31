package alert

// Text that people read in emails. The words are Gemini Neon's, see AGENTS.md. Notifications on the
// phone have their words in the app.

// subjects by label. %s is the name of the camera.
var subjects = map[string]string{
	"person":         "Person at %s",
	"motion":         "Motion at %s",
	"camera_offline": "Camera offline: %s",
	"disk":           "%s cannot write recordings",
	"archive":        "%s cannot reach archive storage",
}

const (
	otherSubject = "%[2]s at %[1]s"                           // %[2]s is a label such as car
	body         = "%s\r\nTime: %s\r\n\r\nSent by JIris.\r\n" // the subject, and the date and time
)
