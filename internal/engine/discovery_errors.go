package engine

import "fmt"

const maxProblemBytes = 64 << 10
const maxDiscoveryErrors = 64

type discoveryErrors struct {
	entries []string
	bytes   int
	omitted int
}

func (d *discoveryErrors) add(message string) {
	// Reserve room for the summary and the separators used in the item error.
	const summaryBytes = 64
	if len(d.entries) >= maxDiscoveryErrors-1 || len(message)+2 > maxProblemBytes-summaryBytes-d.bytes {
		d.omitted++
		return
	}
	d.entries = append(d.entries, message)
	d.bytes += len(message) + 2
}

func (d *discoveryErrors) collision(key, reason string) {
	if len(d.entries) >= maxDiscoveryErrors-1 || len(key) > maxProblemBytes-d.bytes {
		d.omitted++
		return
	}
	d.add(fmt.Sprintf("Cannot create item %q: %s", key, reason))
}

func (d *discoveryErrors) messages() []string {
	if d.omitted > 0 {
		return append(d.entries, fmt.Sprintf("... and %d more errors", d.omitted))
	}
	return d.entries
}
