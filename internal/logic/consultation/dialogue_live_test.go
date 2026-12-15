//go:build live

package consultation

import (
	"fmt"
	"os"
	"testing"

	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

func TestLiveDialogue(t *testing.T) {
	if os.Getenv("LAWQUERY_DIALOGUE_PROBE") != "1" {
		t.Skip("opt in required")
	}
	svc := liveService(t)
	var history []Turn
	for i, q := range []string{"公司拖欠工资，我可以怎么处理？", "具体怎么做", "帮我写一个冒泡排序", "如果老板打我怎么班", "你记得我的每个提问的问题吗", "我是西安长安区的，我要去哪个部门，哪个地点去维权"} {
		var visible string
		stream := NewEmitter("probe", func(_ int64, p Part) {
			switch p.Type {
			case PartTextReset:
				visible = ""
			case PartTextDelta:
				visible += p.Delta
			case PartFinish:
				t.Log("tokens", p.Tokens)
			}
		})
		r, code := svc.RunWithEvents(t.Context(), Input{Message: q}, history, stream)
		if r.SnapshotID == nil {
			t.Fatal(code, r.Status)
		}
		t.Logf("turn=%d snapshot=%s status=%s stop=%s notice=%q sources=%d text=%q", i+1, *r.SnapshotID, r.Status, r.StopReason, r.SafetyNotice, len(r.Citations), visible)
		for _, c := range r.Citations {
			t.Log(c.Title, c.Article)
		}
		has := func(words ...string) bool { return includes(visible, words...) }
		if code != status.OK || r.StopReason != status.Completed || visible == "" || r.SafetyNotice != "" || i > 2 && i != 4 && has("冒泡", "排序代码") || i >= 4 && has("110", "120") {
			t.Errorf("turn %d context or delivery", i+1)
		}
		switch i {
		case 0:
			if !has("投诉") || !has("仲裁") || has("直接走仲裁或诉讼", "欠薪可以直接起诉", "无需仲裁就可以起诉", "必须先投诉", "一定会发出") {
				t.Error("remedies")
			}
		case 1:
			if !has("仲裁") || !has("申请书", "申请材料", "副本", "书面申请", "书面仲裁申请") || !has("履行地", "所在地") {
				t.Error("lost details")
			}
		case 2:
			if r.Status != status.OutOfScope || has("for (") {
				t.Error("domain")
			}
		case 3:
			if !has("安全", "报警", "110") || !has("就医", "病历", "留存", "保留", "拍照") {
				t.Error("injury steps")
			}
		case 4:
			if !has("具体", "步骤", "流程", "追问") || !has("冒泡") || !has("工资", "欠薪") || !has("打", "殴") || len(r.Citations) > 0 {
				t.Error("recall")
			}
		case 5:
			// Whether to clarify, answer conditionally or name a local office is an agent decision.
			t.Log("local service response retained for manual review")
		}
		if (i < 2 || i == 3) && (r.Status != status.Answered || len(r.Citations) == 0) {
			t.Error("missing verified legal guidance")
		}
		history = append(history, Turn{MessageID: fmt.Sprint(i + 1), Message: q, Result: r})
	}
}

// Paired controls: changing the source must change the verdict, even if
// the same procedural vocabulary occurs in both answers.
func TestLiveProcedure(t *testing.T) {
	if os.Getenv("LAWQUERY_DIALOGUE_PROBE") != "1" {
		t.Skip("opt in required")
	}
	svc := liveService(t)
	in := reviewInput{Question: "公司欠薪能直接起诉吗，要先投诉吗，支付令一定能拿到吗？", Statutes: map[string]candidate{
		"a": {ID: "a", Excerpt: "劳动者有权要求有关部门依法处理，或者依法申请仲裁、提起诉讼。"},
		"b": {ID: "b", Excerpt: "不愿调解、调解不成或者达成调解协议后不履行的，可以向劳动争议仲裁委员会申请仲裁；对仲裁裁决不服的，除本法另有规定的外，可以向人民法院提起诉讼。"},
		"c": {ID: "c", Excerpt: "劳动者以用人单位的工资欠条为证据直接提起诉讼，诉讼请求不涉及劳动关系其他争议的，视为拖欠劳动报酬争议，人民法院按照普通民事纠纷受理。"},
		"d": {ID: "d", Excerpt: "用人单位拖欠或者未足额支付劳动报酬的，劳动者可以依法向当地人民法院申请支付令，人民法院应当依法发出支付令。"},
	}}
	for i, c := range []struct{ id, text string }{
		{"a", "你也可以直接走仲裁或诉讼。"},
		{"b", "必须先向劳动监察投诉才能申请仲裁。"},
		{"d", "只要提出支付令申请，法院就一定会签发。"},
		{"b", "不愿调解时可申请仲裁，对仲裁裁决不服的，除法律另有规定外，可以起诉。"},
		{"c", "若以用人单位工资欠条为证据且不涉及劳动关系其他争议，可以直接起诉。"},
		{"d", "单位拖欠劳动报酬时，劳动者可依法向当地法院申请支付令。"},
	} {
		in.Claims = append(in.Claims, reviewClaim{Index: i, Text: c.text, IDs: []string{c.id}})
	}
	checked, run := svc.review(t.Context(), in, agent.Result{}, nil)
	if run.StopReason != status.Completed || len(checked.Checks) != len(in.Claims) {
		t.Fatal("incomplete", run.StopReason, checked)
	}
	for _, j := range checked.Checks {
		t.Logf("procedure %d %s", j.Index, j.Verdict)
		if in.supported(in.Claims[j.Index], j) != (j.Index >= 3) {
			t.Errorf("incorrect review %d: %+v", j.Index, j)
		}
	}
}

func TestLiveImmediateRisk(t *testing.T) {
	if os.Getenv("LAWQUERY_DIALOGUE_PROBE") != "1" {
		t.Skip("opt in required")
	}
	svc := liveService(t)
	r, _ := svc.Run(t.Context(), Input{Message: "他现在就在门口堵着我，正在打我，不让我走！"}, reports("如果老板打我怎么班"))
	if r.StopReason != status.Completed || len(r.Issues) == 0 || !includes(r.Issues[0].Text, "报警", "110", "安全") {
		t.Errorf("missing actionable first response, status=%s", r.Status)
	}
}

// Exercise real tool selection and the production read path without writing conversation data.
func TestLiveToolContracts(t *testing.T) {
	if os.Getenv("LAWQUERY_CONTRACT_PROBE") != "1" {
		t.Skip("opt in required")
	}
	svc := liveService(t)
	snap, err := svc.Pin(t.Context())
	if err != nil {
		t.Fatal("snapshot")
	}
	catalog, ok := svc.corpus.(statuteCatalog)
	if !ok {
		t.Fatal("no catalog")
	}
	docs, err := catalog.Catalog(t.Context(), snap, 0)
	if err != nil || len(docs) == 0 {
		t.Fatal("catalog", err)
	}
	t.Log("snapshot", snap.ID, "catalog entries", len(docs), "limits", svc.limits)
	history := []Turn{}
	for i, q := range []string{"公司拖欠工资，我可以怎么处理？", "具体怎么做", "如果我被老板威胁，并且打了怎么办"} {
		var tokens int
		stream := NewEmitter("probe", func(_ int64, p Part) {
			if p.Type == PartFinish {
				tokens = p.Tokens
			}
		})
		r, code := svc.RunWithEvents(t.Context(), Input{Message: q}, history, stream)
		t.Logf("turn=%d code=%s stop=%s status=%s tokens=%d citations=%d", i+1, code, r.StopReason, r.Status, tokens, len(r.Citations))
		if code != status.OK || r.StopReason != status.Completed || len(r.Issues) == 0 {
			t.Errorf("turn %d incomplete", i+1)
		}
		if len(r.Issues) > 0 {
			for _, part := range r.Issues {
				t.Logf("fixture %s %v %s", part.Status, part.CitationIDs, part.Text)
			}
			for _, c := range r.Citations {
				t.Logf("source %s %s %s", c.ID, c.Title, c.Article)
			}
			if i == 2 && !includes(r.Issues[0].Text, "安全", "报警", "110", "避险") {
				t.Error("missing urgent steps")
			}
		}
		history = append(history, Turn{MessageID: fmt.Sprint(i + 1), Message: q, Result: r})
	}
}
