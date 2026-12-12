//go:build e2e

package e2e

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

// deepLinkPlant is content a person or the model wrote, which a URL must never
// carry. It is long and has characters that survive encoding badly.
const deepLinkPlant = "UT26-PLANTED-CONTENT 7f3a9c: restart payments-api & scale to 3 (ticket #4411)"

// TestUT26_DeepLinksOpenRefuseAndLeakNothing proves ui UT26 for the routes
// this release serves (T6.3): every §7 route opens through sign-in for a
// viewer who may read it, shows the §5.5 message for one who may not, and no
// URL, link target, copied link or request URL holds a token or content. The
// browser half is web/e2e/deeplinks.spec.ts; the later views are T10.2, T11.7.
func TestUT26_DeepLinksOpenRefuseAndLeakNothing(t *testing.T) {
	st := installUIStack(t)
	updateSREConfig(t, func(c *v1.SREConfig) { c.Spec.Mode = v1.ModeEnabled })

	st.mock.push(t, textStep("Noted: "+deepLinkPlant))
	sid, _ := st.startSession(t, "Please look at this. "+deepLinkPlant)
	st.waitRunEnded(t, sid, 3*time.Minute)

	ns := uiNamespace(t, "e2e-ut26")
	p := &v1.SREProposal{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "e2e-ut26-", Namespace: systemNamespace},
		Spec:       v1.SREProposalSpec{Type: v1.ProposalTypeAPI, API: &v1.APIProposal{Requests: []v1.APIRequest{e2eCMCreate(ns, "never", "1")}}, Justification: deepLinkPlant},
	}
	if err := admin.Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		deleteIfPresent(t, &v1.SREProposal{ObjectMeta: metav1.ObjectMeta{Name: p.Name, Namespace: systemNamespace}})
	})

	st.playwright(t, "e2e/deeplinks.spec.ts", caseJSON(t, map[string]string{"session": sid, "proposal": p.Name, "planted": deepLinkPlant}))
	if _, ok := getConfigMap(t, ns, "never"); ok {
		t.Error("opening a deep link executed the proposal")
	}
}
