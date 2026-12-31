// Package jail starts ffmpeg without the rights of the recorder. A camera, or somebody who took one over,
// can send video that makes use of a hole in ffmpeg. In here it finds no network, no settings, no keys,
// and no recordings except the ones that it has to read. It also cannot stop the recorder.
package jail

// Files are the only ones that the program can open, besides the programs and libraries in /usr.
type Files struct {
	Read []string
	// Write has to name files that are there already. The program cannot make new ones.
	Write []string
	// Graphics is a graphics chip, such as /dev/dri/renderD128, or nothing.
	Graphics string
}
