// Package strip manages the connection to the light: finding it, keeping it
// in music mode (reconnecting when it drops off Wi-Fi), watching whether it
// keeps up, and turning it off at the end.
package strip

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/rotisserie/eris"

	"github.com/cybre/yeelight-music-sync/internal/utils"
	"github.com/cybre/yeelight-music-sync/internal/yeelight"
)

// reconnectDelay is the pause before reconnecting after the strip was lost.
const reconnectDelay = 2 * time.Second

// Session streams to the bulb in music mode until it returns or ctx ends.
type Session func(ctx context.Context, music *yeelight.MusicModeBulb) error

// Activity tells Run when there is something to show.
type Activity interface {
	// Idle reports whether nothing has played for a while.
	Idle() bool
	// WaitForSound blocks until something plays, and reports false if ctx
	// ended first.
	WaitForSound(ctx context.Context) bool
	// WaitForIdle blocks until nothing has played for a while, and reports
	// false if ctx ended first.
	WaitForIdle(ctx context.Context) bool
}

// How long the light takes to fade out, in ms: when nothing is playing, and
// at the end.
const (
	idleFade     = 1000
	shutdownFade = 100
)

// errIdle ends a session when the activity has gone idle.
var errIdle = errors.New("nothing playing")

// Run connects to the bulb, turns it on and runs session in music mode until
// ctx ends or session returns nil. If the strip is lost mid-session (it
// occasionally drops off Wi-Fi), it reconnects and starts a new session
// instead of returning; only the first connection has to succeed. At the end
// it turns the bulb off.
//
// With an activity, the bulb is also turned off while it is idle (and so
// from the start, until something plays), and the connection closed: nothing
// at all is sent to it. The session's context ends when the activity goes
// idle; when something plays again, Run reconnects and starts a new one.
func Run(ctx context.Context, logger *slog.Logger, bulb *yeelight.Bulb, activity Activity, session Session) error {
	logger.Info(
		"using yeelight bulb",
		slog.String("id", bulb.ID()),
		slog.String("name", bulb.Name()),
		slog.String("model", bulb.Model()),
		slog.String("firmware_version", bulb.FirmwareVersion()),
		slog.String("support", describeSupport(bulb.Support())),
	)

	if err := bulb.Connect(ctx); err != nil {
		return err
	}
	defer switchOff(ctx, logger, bulb, shutdownFade)

	for {
		if activity != nil && activity.Idle() {
			// Nothing is sent to the bulb while there is nothing to show.
			switchOff(ctx, logger, bulb, idleFade)
			logger.Info("nothing playing; light off until music plays")
			if !activity.WaitForSound(ctx) {
				return nil
			}
			logger.Info("music playing; turning the light on")
		}
		if !bulb.Connected() {
			if err := bulb.Connect(ctx); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				logger.Warn("reconnect failed; retrying", utils.ErrAttr(err), slog.Duration("in", reconnectDelay))
				if !Sleep(ctx, reconnectDelay) {
					return nil
				}
				continue
			}
			logger.Info("reconnected to the strip")
		}

		err := runSession(ctx, logger, bulb, activity, session)
		if errors.Is(err, errIdle) {
			continue // rest, or carry on if music has started again meanwhile
		}
		if err == nil || ctx.Err() != nil || eris.Is(err, context.Canceled) {
			return nil // finished (e.g. visualizer closed) or stopped with Ctrl-C
		}
		logger.Warn("lost the strip; reconnecting", utils.ErrAttr(err), slog.Duration("in", reconnectDelay))
		_ = bulb.Disconnect()
		if !Sleep(ctx, reconnectDelay) {
			return nil
		}
	}
}

// switchOff fades the bulb out over fadeMs and closes the connection, if it
// is open.
func switchOff(ctx context.Context, logger *slog.Logger, bulb *yeelight.Bulb, fadeMs int) {
	if !bulb.Connected() {
		return
	}
	// It must still reach the bulb after ctx is cancelled by Ctrl-C.
	ctx = context.WithoutCancel(ctx)
	if err := bulb.TurnOff(ctx, yeelight.Smooth, fadeMs); err != nil {
		logger.Warn("failed to turn off bulb", utils.ErrAttr(err))
	} else {
		logger.Info("bulb turned off")
	}
	if err := bulb.Disconnect(); err != nil {
		logger.Warn("failed to disconnect from bulb", utils.ErrAttr(err))
	} else {
		logger.Info("bulb disconnected")
	}
}

// runSession turns the bulb on if needed and runs session in music mode,
// until it returns or activity (if any) goes idle, when it returns errIdle.
func runSession(ctx context.Context, logger *slog.Logger, bulb *yeelight.Bulb, activity Activity, session Session) error {
	if bulb.Power() != yeelight.PowerOn {
		if err := bulb.TurnOn(ctx, yeelight.Smooth, 250); err != nil {
			logger.Warn("failed to turn on bulb", utils.ErrAttr(err))
		} else {
			logger.Info("bulb turned on")
		}
	}

	logger.Info("starting music mode")
	return bulb.EnableMusicMode(ctx, func(ctx context.Context, music *yeelight.MusicModeBulb) error {
		// The session's context ends with the session, so whatever it
		// started (a health monitor, say) stops before the next one begins.
		ctx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		if activity != nil {
			go func() {
				if activity.WaitForIdle(ctx) {
					cancel(errIdle)
				}
			}()
		}
		err := session(ctx, music)
		if context.Cause(ctx) == errIdle {
			return errIdle
		}
		return err
	})
}

// Sleep waits for d, returning false if ctx ends first.
func Sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// Resolve finds the bulbs to choose from: the one at addr if given
// ("ip[:port]" or a hardware address), otherwise those that answer discovery.
func Resolve(ctx context.Context, addr string) ([]*yeelight.Bulb, error) {
	if addr != "" {
		bulb, err := yeelight.NewBulbFromAddress(addr)
		if err != nil {
			return nil, eris.Wrap(err, "parse bulb address")
		}
		return []*yeelight.Bulb{bulb}, nil
	}

	bulbs, err := yeelight.Discover(ctx)
	if err != nil {
		return nil, err
	}
	if len(bulbs) == 0 {
		return nil, eris.New("no bulbs available")
	}
	return bulbs, nil
}

const (
	healthInterval = 2 * time.Second
	healthTimeout  = 1500 * time.Millisecond
	// slowReply is a reply time well above the ~10-20 ms an idle bulb
	// needs: the bulb is behind on applying commands.
	slowReply = 250 * time.Millisecond
)

// MonitorHealth times a small query to the bulb every few seconds, so
// the log shows whether the bulb is keeping up with the colour stream. While
// the bulb doesn't answer at all (it occasionally stalls for ~10 s, still
// reading commands it doesn't apply), it calls backoff(true) so colour updates
// slow to a trickle instead of piling up; the first answer calls backoff(false).
func MonitorHealth(ctx context.Context, logger *slog.Logger, bulb *yeelight.Bulb, backoff func(bool)) {
	ticker := time.NewTicker(healthInterval)
	defer ticker.Stop()
	stalled := false
	setStalled := func(s bool) {
		if s == stalled {
			return
		}
		stalled = s
		backoff(s)
		if s {
			logger.Warn("strip stalled; slowing colour updates until it answers")
		} else {
			logger.Info("strip answering again; full update rate")
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		pingCtx, cancel := context.WithTimeout(ctx, healthTimeout)
		rtt, err := bulb.Ping(pingCtx)
		cancel()
		ms := float64(rtt.Microseconds()) / 1000
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			logger.Warn("strip not answering", slog.Duration("waited", healthTimeout), utils.ErrAttr(err))
			setStalled(true)
		case rtt > slowReply:
			logger.Warn("strip slow to answer", slog.Float64("reply_ms", ms))
			setStalled(false)
		default:
			logger.Debug("strip health", slog.Float64("reply_ms", ms))
			setStalled(false)
		}
	}
}

func describeSupport(methods []string) string {
	if methods == nil {
		return "unknown (bulb not discovered)"
	}
	return strings.Join(methods, " ")
}
