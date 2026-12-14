package officialweb

import (
	"os"
	"testing"
)

func TestOfficialPagesLive(t *testing.T) {
	if os.Getenv("LAWQUERY_WEB_LIVE") != "1" {
		t.Skip("explicit live fetch")
	}
	c := New("")
	for topic := range pages {
		t.Run(topic.region+topic.topic, func(t *testing.T) {
			t.Parallel()
			refs, err := c.Search(t.Context(), topic.topic, topic.region)
			if err != nil {
				data, e := c.fetch(t.Context(), pages[topic].link, false)
				t.Error(err, e, len(data), matchParagraph(data, pages[topic].phrase) != "")
				return
			}
			t.Log(refs[0].Title, len(refs[0].Excerpt))
		})
	}
}
