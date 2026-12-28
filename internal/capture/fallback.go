// SPDX-License-Identifier: MIT

package capture

import "time"

// primaryRetry is how long the fallback is used before the primary capture is
// tried again.
const primaryRetry = 2 * time.Second

// fallbackGrabber uses primary (DXGI) and, while that does not work,
// secondary (GDI).
type fallbackGrabber struct {
	openPrimary, openSecondary func() (grabber, error)
	now                        func() time.Time

	primary, secondary grabber
	retryAt            time.Time
}

func (g *fallbackGrabber) Next() (Frame, bool, error) {
	// A lost primary (desktop switch, resolution change) is recreated at once.
	for attempt := 0; attempt < 2; attempt++ {
		if g.primary == nil {
			if g.now().Before(g.retryAt) {
				break
			}
			p, err := g.openPrimary()
			if err != nil {
				g.retryAt = g.now().Add(primaryRetry)
				break
			}
			g.primary = p
		}
		f, changed, err := g.primary.Next()
		if err == nil {
			if f.W == 0 { // no picture yet
				break
			}
			g.closeSecondary()
			return f, changed, nil
		}
		g.primary.Close()
		g.primary = nil
		if attempt == 1 {
			g.retryAt = g.now().Add(primaryRetry)
		}
	}
	if g.secondary == nil {
		s, err := g.openSecondary()
		if err != nil {
			return Frame{}, false, err
		}
		g.secondary = s
	}
	f, changed, err := g.secondary.Next()
	if err != nil {
		g.closeSecondary()
	}
	return f, changed, err
}

func (g *fallbackGrabber) closeSecondary() {
	if g.secondary != nil {
		g.secondary.Close()
		g.secondary = nil
	}
}

func (g *fallbackGrabber) Close() {
	if g.primary != nil {
		g.primary.Close()
		g.primary = nil
	}
	g.closeSecondary()
}
