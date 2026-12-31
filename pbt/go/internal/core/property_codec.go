package core

// The request/response layouts here follow tear-pbt-ffi/src/property.rs.
func encodeConfig(c RunConfig) encoder {
	var w encoder
	w.str(c.TestID)
	w.optStr(c.TestFile)
	p := c.Profile
	w.str(p.Name)
	w.count(p.MaxRuns)
	w.count(p.TargetSteps)
	w.count(p.MaxShrinkTrials)
	w.count(p.MaxShrinkStalls)
	w.optU64(p.SlowCaseMS)
	w.optU64(p.TotalGenerationTimeoutMS)
	w.u64(c.Seed)
	w.optStr(c.Replay)
	w.count(len(c.Examples))
	for _, xfail := range c.Examples {
		w.flag(xfail)
	}
	w.count(len(c.Coverage))
	for _, req := range c.Coverage {
		w.str(req.Label)
		w.f64(req.MinPercent)
	}
	w.count(len(c.Suppressed))
	for _, check := range c.Suppressed {
		w.u8(uint8(check))
	}
	w.flag(c.ShowStats)
	return w
}

func encodeTrial(t TrialReport) encoder {
	var w encoder
	w.u8(uint8(t.Outcome))
	switch t.Outcome {
	case Usage:
		w.str(t.Message)
	case Failed:
		w.origin(t.Origin)
		w.str(t.Message)
		w.u32(t.Value)
	}
	w.spans(t.Spans)
	w.count(len(t.Labels))
	for _, label := range t.Labels {
		w.str(label)
	}
	w.count(len(t.Events))
	for _, event := range t.Events {
		w.str(event.Category)
		w.str(event.Tag)
	}
	w.count(len(t.Targets))
	for _, score := range t.Targets {
		w.str(score.Label)
		w.f64(score.Score)
	}
	w.u64(t.StartedMS)
	w.u64(t.EndedMS)
	return w
}

const (
	doneTag uint32 = iota
	trialTag
	loadTag
	saveTag
	timestampTag
	warnTag
	printTag
)

func decodeNeed(tag uint32, out output) (Need, error) {
	d := decoder{buf: out.msg}
	if tag != trialTag && len(out.words) != 0 {
		d.fail("unexpected words outside a trial")
	}
	var need Need
	switch tag {
	case doneTag:
		need = d.result()
	case trialTag:
		switch d.u8() {
		case 0:
			if len(out.words) != 0 {
				d.fail("unexpected example words")
			}
			need = Example{Index: d.count()}
		case 1:
			need = Explore{Seed: d.u64(), Words: out.words, Next: d.u64()}
		case 2:
			if len(out.words)%3 != 0 {
				d.fail("incomplete replay atom")
			}
			// Unlike optional config fields, the state is on the wire even if absent.
			hasFallback, state := d.flag(), d.u64()
			replay := Replay{Words: out.words}
			if hasFallback {
				replay.Fallback = &state
			}
			need = replay
		default:
			d.fail("unknown trial case")
		}
	case loadTag:
		need = LoadFailures{}
	case saveTag:
		need = SaveFailures{Entries: list(&d, func() FailureEntry {
			return FailureEntry{
				TestID: d.str(), Origin: d.origin(), Token: d.str(),
				Flaky: d.flag(), RecordedAt: d.str(),
			}
		})}
	case timestampTag:
		need = Timestamp{}
	case warnTag:
		need = Warn{Text: d.str()}
	case printTag:
		need = Print{Text: d.str()}
	default:
		d.fail("unknown need tag")
	}
	if err := d.finish(); err != nil {
		return nil, err
	}
	return need, nil
}

func (d *decoder) result() Result {
	res := Result{Seed: d.u64(), Runs: d.count(), Rejected: d.count()}
	res.Statistics = list(d, func() Statistic {
		return Statistic{Category: d.str(), Tag: d.str(), Runs: d.count(), Hits: d.count()}
	})
	res.Targets = list(d, func() Target {
		return Target{Label: d.str(), Score: d.f64()}
	})
	res.Coverage = list(d, func() CoverageResult {
		return CoverageResult{
			Label: d.str(), MinPercent: d.f64(), Runs: d.count(), Percent: d.f64(), Status: d.str(),
		}
	})
	res.Failure = optional(d, d.failure)
	return res
}

func (d *decoder) failure() Failure {
	f := Failure{Kind: FailureKind(d.u8())}
	if f.Kind > UsageFailure {
		d.fail("unknown failure kind")
	}
	f.Example = optional(d, d.count)
	f.Label = d.str()
	f.Message = d.str()
	f.Seed = d.u64()
	f.Origin = optional(d, d.origin)
	f.Value = optional(d, d.u32)
	f.InitialAtoms = d.count()
	f.MinimalAtoms = d.count()
	f.ShrinkTrials = d.count()
	f.ShrinkElapsedMS = d.u64()
	f.Token = optional(d, d.str)
	f.Secondary = list(d, func() SecondaryFailure {
		return SecondaryFailure{
			Origin: d.origin(), Message: d.str(), Value: d.u32(), Token: d.str(),
		}
	})
	f.SavedTo = optional(d, d.str)
	f.StatsTable = optional(d, d.str)
	return f
}
