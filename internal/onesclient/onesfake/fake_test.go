/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package onesfake

import (
	"context"
	"strings"
	"testing"
)

// TestPeeringErrorNamesTheUnknownVPC checks that a peering with an unknown
// VPC is refused with that VPC's name, whichever side it is on.
func TestPeeringErrorNamesTheUnknownVPC(t *testing.T) {
	f := New()
	ctx := context.Background()
	for _, tc := range []struct{ vpc, peer, unknown string }{
		{"no-such-a", "fab1-Storage-VPC", "no-such-a"},
		{"t1-fab1-north-south", "no-such-b", "no-such-b"},
	} {
		for name, err := range map[string]error{
			"create": f.CreateVpcPeering(ctx, "fab1", "p", tc.vpc, tc.peer, ""),
			"delete": f.DeleteVpcPeering(ctx, "fab1", "p", tc.vpc, tc.peer),
		} {
			if err == nil || !strings.HasSuffix(err.Error(), tc.unknown) {
				t.Errorf("%s %s/%s: error %v, want one naming %s", name, tc.vpc, tc.peer, err, tc.unknown)
			}
		}
	}
}
