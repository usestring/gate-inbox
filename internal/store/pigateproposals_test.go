package store

import (
	"errors"
	"testing"
	"time"
)

// Blocks are counted by shape inside the window and dropped past the
// retention; each model call counts toward the day's cap, a failed one
// included, but only one that did not fail settles its shape.
func TestPiGateBlocksAndCalls(t *testing.T) {
	st := openLedger(t)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	p := 0.31
	for _, b := range []PiGateBlock{
		{At: now.Add(-40 * 24 * time.Hour), Shape: "Bash rm -rf <path>", Tool: "bash", Decision: "deny"},
		{At: now.Add(-8 * 24 * time.Hour), Shape: "Bash rm -rf <path>", Tool: "bash", Decision: "deny"},
		{At: now.Add(-time.Hour), Shape: "Bash rm -rf <path>", Tool: "bash", Decision: "deny", Layer: "danger"},
		{At: now, Shape: "Bash rm -rf <path>", Tool: "bash", Decision: "deny", Layer: "classifier", PDeny: &p},
		{At: now, Shape: "Bash git push", Tool: "bash", Decision: "ask"},
	} {
		if err := st.RecordPiGateBlock(b); err != nil {
			t.Fatal(err)
		}
	}
	blocks, n, err := st.PiGateBlocks("Bash rm -rf <path>", now.Add(-7*24*time.Hour), 1)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 || len(blocks) != 1 || blocks[0].Layer != "classifier" || blocks[0].PDeny == nil || *blocks[0].PDeny != p || blocks[0].Input != "{}" {
		t.Fatalf("%d blocks in the window, latest %+v", n, blocks)
	}
	if _, n, _ := st.PiGateBlocks("Bash rm -rf <path>", time.Time{}, 10); n != 3 {
		t.Fatalf("a block past the retention was kept: %d", n)
	}

	if _, err := st.AddPiGateProposal(PiGateProposal{At: now, Shape: "Bash git push", Status: PiProposalFailed, CostUSD: 0.001}); err != nil {
		t.Fatal(err)
	}
	if proposed, _ := st.PiGateShapeProposed("Bash git push"); proposed {
		t.Fatal("a failed call settled its shape")
	}
	if _, err := st.AddPiGateProposal(PiGateProposal{At: now, Shape: "Bash git push", Status: PiProposalWaiting, Kind: "keep_blocking", CostUSD: 0.002}); err != nil {
		t.Fatal(err)
	}
	if proposed, _ := st.PiGateShapeProposed("Bash git push"); !proposed {
		t.Fatal("a waiting proposal did not settle its shape")
	}
	if calls, usd, err := st.PiGateProposalCalls(now.Add(-time.Hour)); err != nil || calls != 2 || usd < 0.0029 || usd > 0.0031 {
		t.Fatalf("calls %d, $%f, %v", calls, usd, err)
	}
}

// Only a waiting proposal can be approved or refused; a refused one can
// still be rejected, and nothing decided can be decided again.
func TestPiGateProposalDecisions(t *testing.T) {
	st := openLedger(t)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	add := func() int64 {
		t.Helper()
		id, err := st.AddPiGateProposal(PiGateProposal{At: now, Shape: "s", Kind: "allow_rule", Rules: []string{"Bash(make seed)"}, Status: PiProposalWaiting})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	approved, rejected, refused := add(), add(), add()
	if err := st.DecidePiGateProposal(approved, true, now); err != nil {
		t.Fatal(err)
	}
	if err := st.DecidePiGateProposal(rejected, false, now); err != nil {
		t.Fatal(err)
	}
	if err := st.RefusePiGateProposal(refused, "it opens a canary"); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"approve an approved one": st.DecidePiGateProposal(approved, true, now),
		"reject an approved one":  st.DecidePiGateProposal(approved, false, now),
		"approve a rejected one":  st.DecidePiGateProposal(rejected, true, now),
		"approve a refused one":   st.DecidePiGateProposal(refused, true, now),
		"refuse an approved one":  st.RefusePiGateProposal(approved, "x"),
		"decide one that is not":  st.DecidePiGateProposal(999, false, now),
	} {
		if !errors.Is(err, ErrPiProposalNotOpen) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := st.DecidePiGateProposal(refused, false, now); err != nil {
		t.Fatalf("rejecting a refused one: %v", err)
	}
	rows, err := st.PiGateProposals(PiProposalApproved)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != approved || !rows[0].DecidedAt.Equal(now) || len(rows[0].Rules) != 1 {
		t.Fatalf("approved: %+v", rows)
	}
	all, _ := st.PiGateProposals()
	byID := map[int64]PiGateProposal{}
	for _, p := range all {
		byID[p.ID] = p
	}
	if byID[refused].Status != PiProposalRejected || byID[refused].CheckNote != "it opens a canary" || byID[rejected].Status != PiProposalRejected {
		t.Fatalf("all: %+v", all)
	}
}
