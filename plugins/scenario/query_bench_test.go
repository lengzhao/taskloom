package scenario_test

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/lengzhao/pluginkit/build"
	"github.com/lengzhao/taskloom/cap/skills"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
	"gopkg.in/yaml.v3"
)

// Exclude fixture setup and writes. The empty inbox should skip unrelated rows:
// every task is unassigned and the agent has no work.
func BenchmarkTaskInbox(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			f := newFixture(b, nil)
			for i := 0; i < n; i++ {
				if _, err := f.tasks.Commands.Create(f.ctx, f.owner, fmt.Sprint(i), taskcommand.Create{ProjectID: "private", Title: "example", Goal: "goal"}); err != nil {
					b.Fatal(err)
				}
			}
			for _, tc := range []struct {
				name, token string
				want        int
			}{{"owner", f.owner, 50}, {"empty", f.agent, 0}} {
				b.Run(tc.name, func(b *testing.B) {
					b.ReportAllocs()
					for i := 0; i < b.N; i++ {
						rows, _, err := f.query.List(f.ctx, tc.token, taskview.ListFilter{Mine: true, Limit: 50})
						if err != nil || len(rows) != tc.want {
							b.Fatal(len(rows), err)
						}
					}
				})
			}
		})
	}
}

func BenchmarkSkillSearch(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			raw, err := os.ReadFile("../../examples/skills/skills.config.yaml")
			if err != nil {
				b.Fatal(err)
			}
			var overlay map[string]any
			if err = yaml.Unmarshal(raw, &overlay); err != nil {
				b.Fatal(err)
			}
			f := newFixture(b, overlay)
			reg, _ := build.GetByID[skills.Registry](f.graph, "sql")
			q, _ := build.GetByID[skills.Queries](f.graph, "skill-query")
			err = f.tx.Do(f.ctx, func(tx context.Context) error {
				for i := 0; i < n; i++ {
					name := fmt.Sprintf("example-%d", i)
					if err := reg.CreateCapability(tx, skills.Capability{Tenant: "t", ID: name, Name: name, Owner: "owner", Visibility: skills.Private}); err != nil {
						return err
					}
					if err := reg.AppendSkillRelease(tx, skills.Release{Tenant: "t", CapabilityID: name, Ref: name, Name: name, Version: "1.0.0"}); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				page, err := q.Search(f.ctx, f.owner, skills.Query{Match: skills.MatchName, Q: "example", Size: 10})
				if err != nil || len(page.Items) != 10 {
					b.Fatal(page, err)
				}
			}
		})
	}
}
