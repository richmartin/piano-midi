package hub

import (
	"reflect"
	"testing"
)

func TestTheQueueIsItsTitlesAndWhereItHasGotTo(t *testing.T) {
	f := newHub(t)
	if titles, index, err := f.Queue(Grand, "anna"); err != nil || len(titles) != 0 || titles == nil || index != -1 {
		t.Fatalf("nothing queued: %v %d %v", titles, index, err)
	}
	f.connect(Grand, "grand", "")
	if err := f.Play(Grand, "anna", []string{"file-id-000001", "file-id-000002"}, PlayOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := f.Next(Grand, "anna"); err != nil {
		t.Fatal(err)
	}
	titles, index, err := f.Queue(Grand, "anna")
	if err != nil || !reflect.DeepEqual(titles, []string{"Prelude", "Nocturne"}) || index != 1 {
		t.Fatalf("%v %d %v", titles, index, err)
	}
	if _, _, err := f.Queue("tab-9", "anna"); err == nil {
		t.Fatal("the queue of a target that is not there")
	}
}
