package dataset

import (
	"reflect"
	"strings"
	"testing"
)

const (
	workedManifest1 = "0816ce95452b2213a15648a462086688f8929c9dd7c6ce9044f6b3ee411ed91d  a.txt\n"
	workedManifest2 = "eb010007096d572acd642c62614447bcc60e931712d53b47b0adaeb3d7ae6129  b.txt.part0001of0002\n"
	workedManifest3 = "96bce4c0f15131cedaa30ca4ee11614ef8fda4cd7757d7bb188be9561550eabd  b.txt.part0002of0002\n"
	workedManifest4 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855  c.txt\n" +
		"c76cd26ee5fe20a8f0bbf376a1cf15fb1f87f203d7e64ca5b650b253af3edafc  d.txt\n"
	workedManifest5 = "4e63a63be541fc6370919f51c9f83b80fa4ec1f04a761cf358d80118080b3655  e/f.txt\n"
	workedWholes    = "038d28386422d08087105f7cdd10bc62eb5b479b49875e9143eec033e559f116  b.txt\n"
)

func TestWorkedExampleManifests(t *testing.T) {
	tests := []struct {
		name string
		text string
		want []Entry
	}{
		{
			name: "demo-000001",
			text: workedManifest1,
			want: []Entry{{Hash: "0816ce95452b2213a15648a462086688f8929c9dd7c6ce9044f6b3ee411ed91d", Path: "a.txt"}},
		},
		{
			name: "demo-000002",
			text: workedManifest2,
			want: []Entry{{Hash: "eb010007096d572acd642c62614447bcc60e931712d53b47b0adaeb3d7ae6129", Path: "b.txt.part0001of0002"}},
		},
		{
			name: "demo-000003",
			text: workedManifest3,
			want: []Entry{{Hash: "96bce4c0f15131cedaa30ca4ee11614ef8fda4cd7757d7bb188be9561550eabd", Path: "b.txt.part0002of0002"}},
		},
		{
			name: "demo-000004",
			text: workedManifest4,
			want: []Entry{
				{Hash: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", Path: "c.txt"},
				{Hash: "c76cd26ee5fe20a8f0bbf376a1cf15fb1f87f203d7e64ca5b650b253af3edafc", Path: "d.txt"},
			},
		},
		{
			name: "demo-000005",
			text: workedManifest5,
			want: []Entry{{Hash: "4e63a63be541fc6370919f51c9f83b80fa4ec1f04a761cf358d80118080b3655", Path: "e/f.txt"}},
		},
		{
			name: "wholes",
			text: workedWholes,
			want: []Entry{{Hash: "038d28386422d08087105f7cdd10bc62eb5b479b49875e9143eec033e559f116", Path: "b.txt"}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := ReadManifest(strings.NewReader(test.text))
			if err != nil {
				t.Fatalf("ReadManifest: %v", err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("got %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestWorkedExampleGroupsSplitFile(t *testing.T) {
	read := func(text string) []Entry {
		t.Helper()
		entries, err := ReadManifest(strings.NewReader(text))
		if err != nil {
			t.Fatalf("ReadManifest: %v", err)
		}
		return entries
	}
	wholes := read(workedWholes)
	got := GroupParts([]DatasetFiles{
		{ID: "demo-000001", Manifest: read(workedManifest1)},
		{ID: "demo-000002", Manifest: read(workedManifest2), Wholes: wholes},
		{ID: "demo-000003", Manifest: read(workedManifest3), Wholes: wholes},
		{ID: "demo-000004", Manifest: read(workedManifest4)},
		{ID: "demo-000005", Manifest: read(workedManifest5)},
	})
	want := []SplitFile{{
		Path:      "b.txt",
		WholeHash: "038d28386422d08087105f7cdd10bc62eb5b479b49875e9143eec033e559f116",
		Parts: []Part{
			{Dataset: "demo-000002", Hash: "eb010007096d572acd642c62614447bcc60e931712d53b47b0adaeb3d7ae6129", Path: "b.txt.part0001of0002", Number: 1, Total: 2},
			{Dataset: "demo-000003", Hash: "96bce4c0f15131cedaa30ca4ee11614ef8fda4cd7757d7bb188be9561550eabd", Path: "b.txt.part0002of0002", Number: 2, Total: 2},
		},
		Missing: false,
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("GroupParts:\n got %#v\nwant %#v", got, want)
	}
}
