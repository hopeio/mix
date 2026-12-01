package mix

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/hopeio/gox/kvstruct"
	"github.com/stretchr/testify/require"
)

func TestParseQueryValuesMatchesURLParseQuery(t *testing.T) {
	cases := []string{
		"",
		"id=42&userId=1001&roomId=2002",
		"name=hello%20world&sort=desc&flag=true",
		"token=a%2Bb&empty=&dup=1&dup=2",
		"a",
		"a=1&&b=2",
	}
	for _, raw := range cases {
		want, err := url.ParseQuery(raw)
		require.NoError(t, err)
		got := parseQueryValues(raw)
		require.Equalf(t, kvstruct.KVsSource(want), got, "raw=%q", raw)
	}
}

type perfBindRequest struct {
	ID       uint64 `json:"id"`
	UserID   uint64 `json:"userId"`
	RoomID   uint64 `json:"roomId"`
	PageNo   uint32 `json:"pageNo"`
	PageSize uint32 `json:"pageSize"`
	Keyword  string `json:"keyword"`
	Status   int32  `json:"status"`
	Sort     string `json:"sort"`
	Locale   string `json:"locale"`
	TraceID  string `json:"traceId"`
}

func BenchmarkCommonBind(b *testing.B) {
	const target = "/?id=42&userId=1001&roomId=2002&pageNo=2&pageSize=20&keyword=hello&status=1&sort=desc&locale=zh-CN&traceId=trace-1"
	req := httptest.NewRequest(http.MethodGet, target, nil)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		var bound perfBindRequest
		if err := CommonBind(RequestSource{Request: req}, &bound); err != nil {
			b.Fatal(err)
		}
	}
}
