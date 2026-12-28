package consultation

import (
	"encoding/json"
	"slices"
	"testing"

	"LawQuery/internal/logic/agent"
)

func TestClauseProofCannotBorrowAnotherParagraph(t *testing.T) {
	c := reviewClaim{Text: "可以申请退款（当天到账）。", IDs: []string{"a"}}
	c.Parts = claimParts(c.Text)
	if !slices.Equal(c.Parts, []string{"可以申请退款", "当天到账"}) {
		t.Fatal(c.Parts)
	}
	in := reviewInput{Statutes: map[string]candidate{
		"a": {Excerpt: "消费者可以申请退款。"},
		"b": {Excerpt: "当天到账。"},
	}}
	j := judgment{Verdict: "rule", Quotes: []passageQuote{{ID: "a", Quote: "可以申请退款"}}}
	for _, proof := range [][]string{nil, {"a"}, {"a", "b"}} {
		j.Proof = proof
		if in.reason(c, j) != "part_mismatch" {
			t.Fatal("uncovered detail accepted", proof)
		}
	}
	in.Statutes["a"] = candidate{Excerpt: "消费者可以申请退款，当天到账。"}
	j.Proof = []string{"a", "a"}
	if !in.supported(c, j) {
		t.Fatal("missing direct support")
	}
	j.Verdict = "mixed"
	if in.supported(c, j) {
		t.Fatal("anchors overrode adverse verdict")
	}
}

func TestOrderedDraftUsesCurrentAndCachedParagraphs(t *testing.T) {
	in := reviewInput{ParagraphCount: 3, Reviewed: map[int]string{1: "已核对依据"},
		Claims: []reviewClaim{{Index: 2, Text: "追问", Question: true}, {Index: 0, Text: "修改后的建议", Question: true}}}
	turn, _ := in.fit(agent.DefaultLimits(), reviewTool(in.Claims...).Definition)
	var shown reviewInput
	if err := json.Unmarshal([]byte(turn.Question.Content), &shown); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(shown.Ordered, []string{"修改后的建议", "已核对依据", "追问"}) || !slices.Equal(shown.Indices, []int{2, 0}) {
		t.Fatal(shown)
	}
	delete(in.Reviewed, 1)
	turn, _ = in.fit(agent.DefaultLimits(), reviewTool(in.Claims...).Definition)
	shown = reviewInput{}
	if err := json.Unmarshal([]byte(turn.Question.Content), &shown); err != nil || len(shown.Ordered) != 0 || shown.coversDraft() {
		t.Fatal(err, shown)
	}
}

func TestPartCorrectionKeepsOriginalEvidenceObligations(t *testing.T) {
	c := reviewClaim{Index: 0, Text: "可以申请退货，无需承担运费。", IDs: []string{"a", "b"}}
	c.Parts = claimParts(c.Text)
	c.PartCount = len(c.Parts)
	in := reviewInput{Claims: []reviewClaim{c}, Statutes: map[string]candidate{
		"a": {Excerpt: "可以申请退货。"},
		"b": {Excerpt: "退货运费由商家承担。"},
	}}
	j := judgment{Index: 0, Verdict: "rule", Quotes: []passageQuote{{ID: "a", Quote: "申请退货"}, {ID: "b", Quote: "运费由商家承担"}}, Proof: []string{"a"}}
	var checked judgments
	pending := in.collect(in, judgments{Checks: []judgment{j}}, &checked)
	if len(pending) != 1 || pending[0].Retry == "" || len(checked.Checks) != 0 || len(in.Reviewed) != 0 {
		t.Fatal(pending, checked)
	}
	j.Proof = []string{"a", "b"}
	if retry := in.collect(in, judgments{Checks: []judgment{j}}, &checked); len(retry) != 0 || len(checked.Checks) != 1 || in.Reviewed[0] != c.Text {
		t.Fatal(retry, checked)
	}
}
