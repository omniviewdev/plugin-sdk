package resourcev2

import resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"

// toHistoryPolicy encodes a type's history declaration. The result owns its storage.
func toHistoryPolicy(v *HistoryPolicy) *resourcepb.HistoryPolicy {
	if v == nil {
		return nil
	}
	p := &resourcepb.HistoryPolicy{Sensitive: v.Sensitive, RecordListings: v.RecordListings}
	if len(v.WithholdLabelValues) > 0 {
		p.WithholdLabelValues = copyStrings(v.WithholdLabelValues)
	}
	return p
}

// historyPolicy decodes a type's history declaration, recording a violated bound
// in d. The result owns its storage.
func (d *adapterDecoder) historyPolicy(p *resourcepb.HistoryPolicy) *HistoryPolicy {
	if p == nil {
		return nil
	}
	if len(p.GetWithholdLabelValues()) > MaxHistoryLabelPatterns {
		d.err = limited("history declares too many label patterns")
		return nil
	}
	v := &HistoryPolicy{Sensitive: p.GetSensitive(), RecordListings: p.GetRecordListings()}
	if len(p.GetWithholdLabelValues()) > 0 {
		v.WithholdLabelValues = copyStrings(p.GetWithholdLabelValues())
	}
	return v
}
