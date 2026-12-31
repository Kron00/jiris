package alert

// Text that people read in emails. The words are Gemini Neon's, see AGENTS.md. Notifications on the
// phone have their words in the app.

// Problems are the labels for something that is wrong with a camera or the box.
var Problems = []string{"camera_offline", "disk", "archive"}

// inApp are the labels that the app has words for. A phone shows the bare key of a text that it does
// not have, so any other label is sent as "other".
var inApp = []string{"person", "car", "truck", "bus", "bicycle", "motorcycle", "dog", "cat", "bird", "horse", "sheep", "cow",
	"bear", "package", "motion", "camera_offline", "disk", "archive"}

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
