package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/looplj/axonhub/internal/ent/privacy"
	"github.com/looplj/axonhub/internal/scopes"
)

type ChannelProbe struct {
	ent.Schema
}

func (ChannelProbe) Mixin() []ent.Mixin {
	return []ent.Mixin{}
}

// Policy matches the channel read rules: probe rows are per-channel throughput statistics.
// The probe writer and GC run under system contexts, so mutations stay unrestricted.
func (ChannelProbe) Policy() ent.Policy {
	return privacy.Policy{Query: privacy.QueryPolicy{
		scopes.APIKeyScopeQueryRule(scopes.ScopeReadChannels),
		scopes.OwnerRule(),
		scopes.UserReadScopeRule(scopes.ScopeReadChannels),
		privacy.AlwaysDenyRule(),
	}}
}

func (ChannelProbe) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("channel_id", "timestamp").
			StorageKey("channel_probes_by_channel_id_timestamp"),
	}
}

func (ChannelProbe) Fields() []ent.Field {
	return []ent.Field{
		field.Int("channel_id").Immutable(),
		field.Int("total_request_count").Immutable(),
		field.Int("success_request_count").Immutable(),
		field.Float("avg_tokens_per_second").Optional().Nillable().Immutable(),
		field.Float("avg_time_to_first_token_ms").Optional().Nillable().Immutable(),
		field.Int64("timestamp").Immutable(),
	}
}

func (ChannelProbe) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("channel", Channel.Type).
			Ref("channel_probes").
			Field("channel_id").
			Required().
			Immutable().
			Unique(),
	}
}
