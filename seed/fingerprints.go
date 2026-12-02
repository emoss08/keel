package seed

// Fingerprints returns every registered seed's current fingerprint by name, the value Plan reports
// in PlanItem.Fingerprint and Apply records, computed without a database: from each seed's name,
// Version, Inputs and Fingerprint function. A caller keys work on the seeds' contents with it, as
// keeltest keys a template database. It reports every problem Validate reports.
func (g *Registry) Fingerprints() (map[string]string, error) {
	gr, err := prepare(g.list())
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(gr.seeds))
	for _, p := range gr.seeds {
		out[p.seed.Name] = p.fingerprint
	}
	return out, nil
}
