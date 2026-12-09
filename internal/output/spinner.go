package output

import (
	"fmt"
	"sync"
	"time"
)

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// Spinner shows progress on stderr while a slow operation runs.
// The returned stop function clears the spinner line; always call it, usually
// with defer:
//
//	stop := r.Spinner("scanning ~/projects")
//	defer stop()
//
// It is a no-op unless output is styled and stderr is a terminal, so JSON
// output and pipes never see spinner characters.
func (r *Renderer) Spinner(msg string) (stop func()) {
	if !r.styled() || !r.opts.StderrTTY || r.opts.Quiet {
		return func() {}
	}

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)

	// A goroutine is a lightweight thread. This one redraws the spinner every
	// 100ms until the done channel is closed.
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for i := 0; ; i++ {
			frame := r.styles.header.Render(spinnerFrames[i%len(spinnerFrames)])
			fmt.Fprintf(r.opts.Stderr, "\r%s %s", frame, msg)
			// select waits on several channel operations at once and runs
			// whichever is ready first.
			select {
			case <-done:
				fmt.Fprint(r.opts.Stderr, "\r\033[K") // return + clear line
				return
			case <-ticker.C:
			}
		}
	}()

	// sync.Once makes stop safe to call more than once.
	var once sync.Once
	return func() {
		once.Do(func() {
			close(done) // closing a channel wakes every receiver
			wg.Wait()   // wait until the line is cleared before printing more
		})
	}
}
