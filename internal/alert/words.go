package alert

// Text that people read in emails. The words are Gemini Neon's, see AGENTS.md. Notifications on the
// phone have their words in the app.
//
// copy: placeholder

// subjects by label. %s is the name of the camera.
var subjects = map[string]string{
	"person":         "Person at %s",
	"motion":         "Motion at %s",
	"camera_offline": "%s is offline",
	"disk":           "%s cannot record",
}

const (
	otherSubject = "%[2]s at %[1]s" // %[2]s is a label such as car
	body         = "%s\r\n%s\r\n"   // the subject, and the date and time
)
