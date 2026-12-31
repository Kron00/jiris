package cameras

import (
	"context"
	"errors"

	"github.com/Kron00/jiris/internal/media"
)

type looker struct{ found chan []*media.Track }

func (l looker) Start(tracks []*media.Track) { l.found <- tracks }
func (l looker) Frame(*media.Frame)          {}

// Look connects to an address and says what is there.
func Look(ctx context.Context, src media.Source) (codec string, width, height int, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	l := looker{make(chan []*media.Track, 8)}
	done := make(chan error, 1)
	go func() { done <- src.Run(ctx, l) }()
	select {
	case tracks := <-l.found:
		cancel()
		<-done
		for _, t := range tracks {
			if t.Video {
				codec, width, height = describe(t.Codec)
				return codec, width, height, nil
			}
		}
		return "", 0, 0, errors.New("no video")
	case err := <-done:
		return "", 0, 0, err
	}
}
