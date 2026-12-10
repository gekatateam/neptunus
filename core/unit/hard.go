package unit

import (
	"sync"

	"github.com/gekatateam/neptunus/core"
	"github.com/gekatateam/neptunus/metrics"
)

type procHardUnit struct {
	p    core.Processor
	f    []fToCh
	wg   *sync.WaitGroup
	in   chan *core.Event
	out  chan *core.Event
	drop chan *core.Event

	realin  <-chan *core.Event
	realout chan<- *core.Event
}

func newProcessorHardUnit(p core.Processor, f []core.Filter, realin <-chan *core.Event, bufferSize int) (unit *procHardUnit, unitOut <-chan *core.Event, chansStats []metrics.ChanStatsFunc) {
	drop := make(chan *core.Event)
	out := make(chan *core.Event)
	in := make(chan *core.Event, bufferSize)
	realout := make(chan *core.Event, bufferSize)

	unit = &procHardUnit{
		p:       p,
		f:       make([]fToCh, 0, len(f)),
		wg:      &sync.WaitGroup{},
		in:      in,
		out:     out,
		drop:    drop,
		realin:  realin,
		realout: realout,
	}

	for _, filter := range f {
		chansStats = append(chansStats, registerChan(in, filter, metrics.ChanIn, core.KindFilter))
		acceptsChan := make(chan *core.Event, bufferSize)
		filter.SetChannels(in, unit.out, acceptsChan)
		in = acceptsChan // connect current filter success output to next filter/plugin input
		unit.f = append(unit.f, fToCh{filter, acceptsChan})
	}

	if len(f) == 0 {
		chansStats = append(chansStats, registerChan(realin, p, metrics.ChanIn, core.KindProcessor, "prefetch"))
	} else {
		chansStats = append(chansStats, registerChan(realin, f[0], metrics.ChanIn, core.KindFilter, "prefetch"))
	}

	chansStats = append(chansStats, registerChan(in, p, metrics.ChanIn, core.KindProcessor))
	chansStats = append(chansStats, registerChan(drop, p, metrics.ChanDrop, core.KindProcessor))

	p.SetChannels(in, unit.out, unit.drop)
	return unit, realout, chansStats
}

// starts events processing
// this function returns when the input channel is closed and read out to the end
// in the end, it closes the outgoing channel, which is incoming for a next consumer in a pipeline
func (u *procHardUnit) Run() {
	// run filters
	// first filter will stop when its input channel - u.in - closes
	// the input channel for the next filter is closed at the exit of the current filter goroutine
	for _, v := range u.f {
		u.wg.Add(1)
		go func(f core.Filter, c chan<- *core.Event) {
			f.Run() // blocking call, loop inside
			close(c)
			u.wg.Done()
		}(v.f, v.c)
	}

	// run processor
	// processor will stop when its input channel closed
	// it will happen when all filters are stopped
	// or, if no filters are set, when the u._in channel is closed
	u.wg.Add(1)
	go func() {
		u.p.Run()
		u.wg.Done()
	}()

	for e := range u.realin {
		uuid := e.UUID
		u.in <- e

	CONTROL_LOOP:
		for {
			select {
			case result := <-u.out:
				u.realout <- result
				if result.UUID == uuid {
					break CONTROL_LOOP
				}
			case drop := <-u.drop:
				drop.Done()
				if drop.UUID == uuid {
					break CONTROL_LOOP
				}
			}
		}
	}

	close(u.in) // close input channel for filters and processor
	// then, we wait until all goroutines are finished
	// and close the outgoing channel - which is the incoming channel for the next processor or output
	u.wg.Wait()
	close(u.drop)
	close(u.out)
	close(u.realout)
}
