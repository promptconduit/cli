package client

import (
	"context"
	"errors"

	"github.com/promptconduit/cli/internal/envelope"
	"github.com/promptconduit/cli/internal/eventlog"
)

// SendEvents uploads envs now, in batches, bypassing the spool. It is for
// events rebuilt from files the caller can read again: on an error the caller
// sends them all again later, and the server ignores the event ids it has.
// rejected counts events the server refused for good.
func (c *Client) SendEvents(ctx context.Context, envs []*envelope.RawEventEnvelope) (rejected int, err error) {
	if !c.config.ShouldSend() {
		return 0, errors.New("cloud sending is off")
	}
	var batch [][]byte
	size := 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		var rep SpoolFlushReport
		for _, r := range c.sendSpoolBatch(ctx, batch, &rep) {
			switch r {
			case eventlog.ReplayDelivered:
			case eventlog.ReplayRejected:
				rejected++
			default:
				if rep.StopErr != nil {
					return rep.StopErr
				}
				return errors.New("the server didn't take every event; they are sent again next time")
			}
		}
		batch, size = nil, 0
		return nil
	}
	for _, env := range envs {
		data, err := env.ToJSON()
		if err != nil {
			return rejected, err
		}
		if len(batch) == BatchMaxEvents || (len(batch) > 0 && size+len(data) > BatchMaxBytes) {
			if err := flush(); err != nil {
				return rejected, err
			}
		}
		batch = append(batch, data)
		size += len(data) + 1
	}
	return rejected, flush()
}
