package local

import (
	"testing"

	"google.golang.org/grpc"

	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// Every method of Foundry's API and the install's directory is either served
// or refused for a reason: a new one is decided, not forgotten.
func TestMethodsAreExhaustive(t *testing.T) {
	seen := map[string]bool{}
	for _, service := range []grpc.ServiceDesc{foundryv1.FoundryService_ServiceDesc, foundryv1.FoundryEventsService_ServiceDesc, directoryv1.DirectoryService_ServiceDesc} {
		for _, m := range service.Methods {
			method := "/" + service.ServiceName + "/" + m.MethodName
			seen[method] = true
			_, served := methods[method]
			why, refuse := refused[method]
			switch {
			case served == refuse:
				t.Errorf("%s: served %v, refused %v: it must be exactly one", method, served, refuse)
			case refuse && why == "":
				t.Errorf("%s is refused for no reason", method)
			}
		}
	}
	for method := range refused {
		if !seen[method] {
			t.Errorf("%s is refused, and no service has it", method)
		}
	}
}

// refused are the methods of Foundry's API a standalone install doesn't serve,
// with what it lacks.
var refused = map[string]string{
	foundry("GetFoundryPlan"):           noPlans,
	foundry("ListFoundryPlans"):         noPlans,
	foundry("CreateFoundryProCheckout"): noPlans,
	foundry("CancelFoundryPro"):         noPlans,
	foundry("ResumeFoundryPro"):         noPlans,
	foundry("GetFoundryUsage"):          noPlans,

	foundry("UpdateFoundryEnrichment"):   noLookups,
	foundry("StopFoundryLoadEnrichment"): noLookups,

	foundry("CreateFoundryEventSourceToken"):                                 noSenders,
	foundry("ListFoundryEventSourceTokens"):                                  noSenders,
	foundry("RevokeFoundryEventSourceToken"):                                 noSenders,
	foundry("ListFoundryEventBatches"):                                       noSenders,
	foundry("ListFoundryEventPieces"):                                        noSenders,
	"/helix.foundry.v1.FoundryEventsService/SendFoundryEvents":               noSenders,
	"/helix.foundry.v1.FoundryEventsService/ValidateFoundryEventSourceToken": noSenders,
	"/helix.foundry.v1.FoundryEventsService/CallFoundryGateway":              noSenders,
	"/helix.foundry.v1.FoundryEventsService/CreateFoundryReminder":           noReminders,
	"/helix.foundry.v1.FoundryEventsService/StopFoundryReminders":            noReminders,

	foundry("PublishFoundryDashboard"):                                 noPublicLinks,
	foundry("UnpublishFoundryDashboard"):                               noPublicLinks,
	"/helix.foundry.v1.FoundryEventsService/GetSharedFoundryDashboard": noPublicLinks,
	foundry("GetFoundryDashboardSettings"):                             noPublicLinks,
	foundry("UpdateFoundryDashboardSettings"):                          noPublicLinks,
	foundry("SetFoundryMemberRestricted"):                              noMembers,
	foundry("CreateFoundryTeam"):                                       noMembers,
	foundry("UpdateFoundryTeam"):                                       noMembers,
	foundry("DeleteFoundryTeam"):                                       noMembers,

	foundry("CreateOntologyVersion"): notCalled,

	foundry("FinishFoundrySlackInstall"):                                noFinish,
	foundry("DisconnectFoundrySlack"):                                   noDisconnect,
	foundry("GetFoundrySlackUserSearch"):                                noUserSearch,
	foundry("StartFoundrySlackUserSearch"):                              noUserSearch,
	foundry("FinishFoundrySlackUserSearch"):                             noUserSearch,
	foundry("DeleteFoundrySlackUserSearch"):                             noUserSearch,
	foundry("GetFoundryGmail"):                                          noGmail,
	foundry("StartFoundryGmail"):                                        noGmail,
	foundry("FinishFoundryGmail"):                                       noGmail,
	foundry("DeleteFoundryGmail"):                                       noGmail,
	foundry("GetFoundryGmailDraft"):                                     noGmail,
	foundry("SendFoundryGmailDraft"):                                    noGmail,
	foundry("CloseFoundryGmailDraft"):                                   noGmail,
	"/helix.foundry.v1.FoundryEventsService/ReceiveSlackRequest":        noDoor,
	"/helix.foundry.v1.FoundryEventsService/RecordFoundrySlackFeedGaps": noDoor,
	// Helix's side of the relay.
	foundry("AuthorizeFoundryRelayLink"):                                   noRelayLinks,
	foundry("ListFoundryRelayLinks"):                                       noRelayLinks,
	foundry("RevokeFoundryRelayLink"):                                      noRelayLinks,
	"/helix.foundry.v1.FoundryEventsService/ValidateFoundryRelayToken":     noDoor,
	"/helix.foundry.v1.FoundryEventsService/RedeemFoundryRelayCode":        noDoor,
	"/helix.foundry.v1.FoundryEventsService/ClaimFoundryRelayDeliveries":   noDoor,
	"/helix.foundry.v1.FoundryEventsService/CallSlackForRelay":             noDoor,
	"/helix.foundry.v1.FoundryEventsService/StartFoundryRelaySlackInstall": noDoor,
	"/helix.foundry.v1.FoundryEventsService/RevokeFoundryRelayToken":       noDoor,

	foundry("DeleteFoundryOntologyDocument"):    noOntologySets,
	foundry("ListFoundryOntologyDocumentSets"):  noOntologySets,
	foundry("DeleteFoundryOntologyDocumentSet"): noOntologySets,
}

const (
	noPlans        = "an install sells no plan"
	noLookups      = "an install has no lookup provider"
	noSenders      = "an API source's senders, and a SharePoint Server connection's gateway, reach it through a door an install doesn't run"
	noReminders    = "reminders come from the hosted site's landing page, through a door an install doesn't run"
	noMembers      = "an install has one owner, so no other members or teams"
	noPublicLinks  = "public dashboard links are hosted only, served by a door an install doesn't run"
	notCalled      = "the local site doesn't call it"
	noOntologySets = "documents are the workspace's: the site calls the workspace's routes"
	noFinish       = "Helix finishes a relayed install, and sends its owner back"
	noDisconnect   = "Helix holds a relayed install: unlinking the install from Helix, or removing the app in Slack, disconnects it"
	noDoor         = "Helix receives Slack for a local install"
	noUserSearch   = "Founder searches Slack as a person on Helix's hosted Foundry only: an install reaches Slack through Helix's relay, which carries no user token"
	noGmail        = "Founder reads a person's Gmail on Helix's hosted Foundry only: an install has no Google client"
	noRelayLinks   = "Helix keeps the links of the installs it relays Slack to"
)
