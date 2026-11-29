package link

import (
	"reflect"
	"testing"

	"github.com/RHCloud1/sallyport/internal/door"
)

func TestRoundTrip(t *testing.T) {
	key := door.NewKey().String()
	for _, l := range []Link{
		{Name: "alice", Server: "1.2.3.4", Port: 443, Key: key},
		{Name: "香港 1", Server: "drive.example.com", Port: 8443, Key: key, Door: "/x/", Pin: "ab12",
			Endpoints: []string{"104.16.1.2", "162.159.5.6:2053"}, DriveUser: "u", DrivePass: "p&w=d"},
		{Server: "2001:db8::1", Port: 443, Key: key},
		{Server: "2001:db8::1", Port: 2053, Key: key},
	} {
		s := l.String()
		got, err := Parse(s)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		if !reflect.DeepEqual(*got, l) {
			t.Errorf("%s:\n got %+v\nwant %+v", s, *got, l)
		}
	}
}

func TestReject(t *testing.T) {
	for _, s := range []string{"", "https://x", "sallyport://1.2.3.4", "sallyport://short@1.2.3.4", "sallyport://" + door.NewKey().String() + "@"} {
		if _, err := Parse(s); err == nil {
			t.Errorf("Parse(%q) accepted", s)
		}
	}
}
