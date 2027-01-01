package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// sourceFromProto splits a config into the kind its settings read with
// (Catalog.KindFor), its stored settings and the credential. API keys are
// trimmed; a database password is kept byte for byte. secretless is access
// that needs no credential: an S3 role, an event source, whose fields are
// its sends' and never a request's, or a Slack connection through Helix's
// Slack app, whose install the caller opens.
func sourceFromProto(catalog *connector.Catalog, cfg *foundryv1.ConnectorConfig) (_ connector.Kind, _ connector.Source, secretless bool, _ error) {
	var (
		name     string
		settings any
		secret   string
	)
	switch k := cfg.GetKind().(type) {
	case *foundryv1.ConnectorConfig_Mollie:
		name, settings, secret = "mollie", struct{}{}, strings.TrimSpace(k.Mollie.GetApiKey())
	case *foundryv1.ConnectorConfig_Stripe:
		name, settings, secret = "stripe", connector.StripeSettings{}, strings.TrimSpace(k.Stripe.GetApiKey())
	case *foundryv1.ConnectorConfig_Workos:
		name, settings, secret = "workos", struct{}{}, strings.TrimSpace(k.Workos.GetApiKey())
	case *foundryv1.ConnectorConfig_Posthog:
		p := k.Posthog
		name, secret = "posthog", strings.TrimSpace(p.GetApiKey())
		ph := connector.PostHogSettings{Region: p.GetRegion(), Host: p.GetHost(), ProjectID: p.GetProjectId(), EventDays: int(p.GetEventDays()),
			Mode: p.GetMode()}
		if b := p.GetExportBucket(); b != nil {
			ph.ExportBucket = &connector.S3Settings{Bucket: b.GetBucket(), Prefix: b.GetPrefix(), Region: b.GetRegion()}
			if role := b.GetRole(); role != nil {
				ph.ExportBucket.Role = &connector.S3Role{ARN: role.GetRoleArn()}
			}
		}
		settings = ph
	case *foundryv1.ConnectorConfig_Github:
		g := k.Github
		name, secret = "github", strings.TrimSpace(g.GetToken())
		settings = connector.GitHubSettings{Repos: g.GetRepos(), ReviewDays: int(g.GetReviewDays())}
	case *foundryv1.ConnectorConfig_Linear:
		name, settings, secret = "linear", struct{}{}, strings.TrimSpace(k.Linear.GetApiKey())
	case *foundryv1.ConnectorConfig_Calcom:
		name, settings, secret = "calcom", struct{}{}, strings.TrimSpace(k.Calcom.GetApiKey())
	case *foundryv1.ConnectorConfig_Granola:
		g := k.Granola
		name, settings, secret = "granola", connector.GranolaSettings{Transcripts: g.GetTranscripts()}, strings.TrimSpace(g.GetApiKey())
	case *foundryv1.ConnectorConfig_Slack:
		sl := k.Slack
		slack := connector.SlackSettings{HistoryDays: int(sl.GetHistoryDays())}
		if sl.GetHelixApp() != nil {
			slack.Credential, secretless = connector.SlackCredentialApp, true
		}
		name, settings, secret = foundrymodel.ConnectorKindSlack, slack, strings.TrimSpace(sl.GetBotToken())
	case *foundryv1.ConnectorConfig_Notion:
		n := k.Notion
		notion := connector.NotionSettings{Tables: n.GetTables()}
		if n.GetPages() == foundryv1.NotionPages_NOTION_PAGES_DATABASE_ROWS {
			notion.Pages = connector.NotionDatabaseRows
		}
		name, settings, secret = "notion", notion, strings.TrimSpace(n.GetToken())
	case *foundryv1.ConnectorConfig_Google:
		g := k.Google
		name, secret = "google", strings.TrimSpace(g.GetServiceAccountKey())
		google := connector.GoogleSettings{Subject: g.GetSubject(), EventDays: int(g.GetEventDays())}
		// Unset reads every file; set, even empty, is a scope, which Prepare checks.
		if folders := g.GetDriveFolders(); folders != nil {
			google.Folders = &connector.GoogleFolders{IDs: folders.GetFolderIds(), PDFSetPerFolder: folders.GetPdfSetPerFolder()}
		}
		settings = google
	case *foundryv1.ConnectorConfig_Databuddy:
		d := k.Databuddy
		name, secret = "databuddy", strings.TrimSpace(d.GetApiKey())
		settings = connector.DatabuddySettings{WebsiteIDs: d.GetWebsiteIds(), HistoryDays: int(d.GetHistoryDays())}
	case *foundryv1.ConnectorConfig_Attio:
		name, settings, secret = "attio", struct{}{}, strings.TrimSpace(k.Attio.GetApiKey())
	case *foundryv1.ConnectorConfig_Hubspot:
		name, settings, secret = "hubspot", struct{}{}, strings.TrimSpace(k.Hubspot.GetApiKey())
	case *foundryv1.ConnectorConfig_Postgres:
		name, settings, secret = "postgres", databaseSettings(k.Postgres), k.Postgres.GetPassword()
	case *foundryv1.ConnectorConfig_Mysql:
		name, settings, secret = "mysql", databaseSettings(k.Mysql), k.Mysql.GetPassword()
	case *foundryv1.ConnectorConfig_Sqlserver:
		name, settings, secret = "sqlserver", databaseSettings(k.Sqlserver), k.Sqlserver.GetPassword()
	case *foundryv1.ConnectorConfig_Snowflake:
		sf := k.Snowflake
		name, secret = "snowflake", strings.TrimSpace(sf.GetPrivateKey())
		settings = connector.SnowflakeSettings{Account: sf.GetAccount(), User: sf.GetUser(), Role: sf.GetRole(), Warehouse: sf.GetWarehouse(),
			Database: sf.GetDatabase(), Schemas: sf.GetSchemas(), Tables: sf.GetTables(), CursorColumns: sf.GetCursorColumns()}
	case *foundryv1.ConnectorConfig_Oracle:
		o := k.Oracle
		name, secret = "oracle", o.GetPassword()
		settings = connector.OracleSettings{Host: o.GetHost(), Port: int(o.GetPort()), ServiceName: o.GetServiceName(), User: o.GetUser(),
			Schemas: o.GetSchemas(), Tables: o.GetTables(), DisableTLS: o.GetDisableTls(), CA: o.GetCa(), ServerCertDN: o.GetServerCertDn(),
			CursorColumns: o.GetCursorColumns()}
	case *foundryv1.ConnectorConfig_SapHana:
		h := k.SapHana
		name, secret = "sap_hana", h.GetPassword()
		settings = connector.SAPHanaSettings{Host: h.GetHost(), Port: int(h.GetPort()), User: h.GetUser(), Schemas: h.GetSchemas(),
			Tables: h.GetTables(), DisableTLS: h.GetDisableTls(), CA: h.GetCa(), CursorColumns: h.GetCursorColumns()}
	case *foundryv1.ConnectorConfig_Bigquery:
		bq := k.Bigquery
		name, secret = "bigquery", strings.TrimSpace(bq.GetServiceAccountKey())
		settings = connector.BigQuerySettings{Project: bq.GetProject(), Datasets: bq.GetDatasets(), Tables: bq.GetTables(),
			CursorColumns: bq.GetCursorColumns()}
	case *foundryv1.ConnectorConfig_Clickhouse:
		ch := k.Clickhouse
		keys := map[string][]string{}
		for table, key := range ch.GetKeyColumns() {
			keys[table] = key.GetColumns()
		}
		// A password is kept byte for byte, as a database's.
		name, secret = "clickhouse", ch.GetPassword()
		settings = connector.ClickHouseSettings{Host: ch.GetHost(), Port: int(ch.GetPort()), User: ch.GetUser(), Databases: ch.GetDatabases(),
			Tables: ch.GetTables(), DisableTLS: ch.GetDisableTls(), CA: ch.GetCa(), CursorColumns: ch.GetCursorColumns(), KeyColumns: keys}
	case *foundryv1.ConnectorConfig_Mongodb:
		m := k.Mongodb
		uri, password, err := connector.MongoDBPassword(m.GetConnectionString())
		if err != nil {
			return nil, connector.Source{}, false, connectorError(context.Background(), err)
		}
		// A password is kept byte for byte, as a database's.
		name, secret = "mongodb", m.GetPassword()
		if secret == "" {
			secret = password
		}
		settings = connector.MongoDBSettings{URI: uri, Databases: m.GetDatabases(), Tables: m.GetTables(), CursorFields: m.GetCursorFields(),
			SampleSize: int(m.GetSampleSize()), CA: m.GetCa()}
	case *foundryv1.ConnectorConfig_S3:
		c := k.S3
		s3 := connector.S3Settings{Bucket: c.GetBucket(), Prefix: c.GetPrefix(), Region: c.GetRegion(), Tables: c.GetTables(),
			WholeRecords: c.WholeRecords == nil || c.GetWholeRecords()}
		switch auth := c.GetAuth().(type) {
		case *foundryv1.S3ConnectorConfig_Role:
			s3.Role, secretless = &connector.S3Role{ARN: auth.Role.GetRoleArn()}, true
		case *foundryv1.S3ConnectorConfig_Keys:
			s3.Keys = &connector.S3Keys{AccessKeyID: auth.Keys.GetAccessKeyId(), Endpoint: auth.Keys.GetEndpoint()}
			secret = strings.TrimSpace(auth.Keys.GetSecretAccessKey())
		}
		name, settings = "s3", s3
	case *foundryv1.ConnectorConfig_Events:
		// Each field only when the request carries it: an update that leaves one out keeps it.
		e := k.Events
		// events-only: an API source's config; a Clay source's is the case below.
		name, settings, secretless = foundrymodel.ConnectorKindEvents, connector.EventsSettings{Description: e.Description, TextField: e.TextField, IDField: e.IdField}, true
	case *foundryv1.ConnectorConfig_Clay:
		// As an API source's, with the Clay column its rows' ids come from.
		c := k.Clay
		name, secretless = foundrymodel.ConnectorKindClay, true
		settings = connector.EventsSettings{Description: c.Description, TextField: c.TextField, KeyColumn: c.KeyColumn}
	case *foundryv1.ConnectorConfig_Salesforce:
		sf := k.Salesforce
		name, secret = "salesforce", strings.TrimSpace(sf.GetConsumerSecret())
		settings = connector.SalesforceSettings{MyDomain: sf.GetMyDomain(), ConsumerKey: sf.GetConsumerKey()}
	case *foundryv1.ConnectorConfig_Atlassian:
		a := k.Atlassian
		s := connector.AtlassianSettings{Site: a.GetSiteUrl(), Email: a.GetEmail()}
		switch {
		case a.GetJira():
			s.Jira = &connector.AtlassianJira{Projects: a.GetProjectKeys()}
		case len(a.GetProjectKeys()) > 0:
			return nil, connector.Source{}, false, status.Error(codes.InvalidArgument, "project keys need Jira on")
		}
		switch {
		case a.GetConfluence():
			s.Confluence = &connector.AtlassianConfluence{Spaces: a.GetSpaceKeys()}
		case len(a.GetSpaceKeys()) > 0:
			return nil, connector.Source{}, false, status.Error(codes.InvalidArgument, "space keys need Confluence on")
		}
		name, settings, secret = "atlassian", s, strings.TrimSpace(a.GetApiToken())
	case *foundryv1.ConnectorConfig_Microsoft365:
		m := k.Microsoft365
		name, secret = "microsoft365", strings.TrimSpace(m.GetClientSecret())
		settings = connector.Microsoft365Settings{TenantID: m.GetTenantId(), ClientID: m.GetClientId(), Sites: m.GetSites(), OneDrive: m.GetOneDrive(),
			Teams: m.GetTeams()}
	case *foundryv1.ConnectorConfig_Redshift:
		r := k.Redshift
		rs := connector.RedshiftSettings{Host: r.GetHost(), Port: int(r.GetPort()), Database: r.GetDatabase(), Schema: r.GetSchema(),
			Tables: r.GetTables(), CursorColumns: r.GetCursorColumns()}
		switch auth := r.GetAuth().(type) {
		case *foundryv1.RedshiftConnectorConfig_Password:
			// Kept byte for byte, as every database password.
			rs.Password, secret = &connector.RedshiftPassword{User: auth.Password.GetUser()}, auth.Password.GetPassword()
		case *foundryv1.RedshiftConnectorConfig_Role:
			rs.Role, secretless = &connector.RedshiftRole{ARN: auth.Role.GetRoleArn()}, true
		}
		name, settings = "redshift", rs
	case *foundryv1.ConnectorConfig_Databricks:
		d := k.Databricks
		db := connector.DatabricksSettings{Host: d.GetWorkspaceUrl(), WarehouseID: d.GetWarehouseId(), Catalogs: d.GetCatalogs(),
			Schemas: d.GetSchemas(), Tables: d.GetTables(), CursorColumns: d.GetCursorColumns()}
		switch auth := d.GetAuth().(type) {
		case *foundryv1.DatabricksConnectorConfig_Oauth:
			db.ClientID, secret = auth.Oauth.GetClientId(), strings.TrimSpace(auth.Oauth.GetClientSecret())
		case *foundryv1.DatabricksConnectorConfig_Token:
			secret = strings.TrimSpace(auth.Token.GetToken())
		default:
			return nil, connector.Source{}, false, status.Error(codes.InvalidArgument, "choose how Helix signs in to Databricks: oauth or token")
		}
		name, settings = "databricks", db
	case *foundryv1.ConnectorConfig_Powerbi:
		p := k.Powerbi
		name, secret = "powerbi", strings.TrimSpace(p.GetClientSecret())
		settings = connector.PowerBISettings{TenantID: p.GetTenantId(), ClientID: p.GetClientId(), Workspaces: p.GetWorkspaces(), Tables: p.GetTables()}
	case *foundryv1.ConnectorConfig_Convex:
		c := k.Convex
		name, secret = "convex", strings.TrimSpace(c.GetApiKey())
		settings = connector.ConvexSettings{URL: c.GetDeploymentUrl(), Tables: c.GetTables()}
	case *foundryv1.ConnectorConfig_Shopify:
		s := k.Shopify
		name, secret = "shopify", strings.TrimSpace(s.GetApiKey())
		settings = connector.ShopifySettings{Shop: s.GetShop(), ClientID: s.GetClientId(), HistoryStart: s.GetHistoryStart(), Sales: s.GetSales()}
	case *foundryv1.ConnectorConfig_Klaviyo:
		c := k.Klaviyo
		name, secret = "klaviyo", strings.TrimSpace(c.GetApiKey())
		settings = connector.KlaviyoSettings{HistoryStart: c.GetHistoryStart(), EventMetricIDs: c.GetEventMetricIds(), SegmentIDs: c.GetSegmentIds(),
			ConversionMetricID: c.GetConversionMetricId(), PredictiveAnalytics: c.GetPredictiveAnalytics()}
	case *foundryv1.ConnectorConfig_MetaAds:
		m := k.MetaAds
		name, secret = "meta_ads", strings.TrimSpace(m.GetApiKey())
		settings = connector.MetaAdsSettings{AdAccountIDs: m.GetAdAccountIds(), HistoryStart: m.GetHistoryStart(), ProductInsights: m.GetProductInsights(),
			ProductMonths: int(m.GetProductMonths()), Breakdowns: m.GetBreakdowns(), CatalogIDs: m.GetCatalogIds(), MonthlyInvoices: m.GetMonthlyInvoices()}
	case *foundryv1.ConnectorConfig_GoogleAds:
		g := k.GoogleAds
		name, secret = "google_ads", strings.TrimSpace(g.GetCredentialsJson())
		settings = connector.GoogleAdsSettings{LoginCustomerID: g.GetLoginCustomerId(), CustomerIDs: g.GetCustomerIds(), HistoryStart: g.GetHistoryStart(),
			RecentDays: int(g.GetRecentDays())}
	case *foundryv1.ConnectorConfig_MicrosoftAds:
		m := k.MicrosoftAds
		name, secret = "microsoft_ads", strings.TrimSpace(m.GetCredentialsJson())
		settings = connector.MicrosoftAdsSettings{ClientID: m.GetClientId(), CustomerID: m.GetCustomerId(),
			AccountID: m.GetAccountId(), HistoryStart: m.GetHistoryStart()}
	case *foundryv1.ConnectorConfig_AmazonSeller:
		a := k.AmazonSeller
		// Both secrets are one credential: both blank keep the stored one, and one alone is refused by Prepare.
		name, secret = "amazon_seller", connector.AmazonSellerSecret(a.GetClientSecret(), a.GetRefreshToken())
		settings = connector.AmazonSellerSettings{Region: a.GetRegion(), MarketplaceIDs: a.GetMarketplaceIds(), ClientID: a.GetClientId(),
			HistoryStart: a.GetHistoryStart(), ExtraTables: a.GetExtraTables(), ReportMonths: int(a.GetReportMonths())}
	case *foundryv1.ConnectorConfig_TripleWhale:
		tw := k.TripleWhale
		name, secret = "triple_whale", strings.TrimSpace(tw.GetApiKey())
		settings = connector.TripleWhaleSettings{ShopID: strings.TrimSpace(tw.GetShopId()), Currency: strings.TrimSpace(tw.GetCurrency()), Timezone: strings.TrimSpace(tw.GetTimezone()), HistoryStart: strings.TrimSpace(tw.GetHistoryStart()), Campaigns: tw.GetCampaigns(), OrderCosts: tw.GetOrderCosts(), AdBids: tw.GetAdBids(), Reports: tw.GetReports()}
	case *foundryv1.ConnectorConfig_Paypal:
		p := k.Paypal
		name, secret = "paypal", strings.TrimSpace(p.GetClientSecret())
		settings = connector.PayPalSettings{ClientID: p.GetClientId(), StartDate: p.GetStartDate(), EndDate: p.GetEndDate()}
	case *foundryv1.ConnectorConfig_Sevdesk:
		name, secret = "sevdesk", strings.TrimSpace(k.Sevdesk.GetApiKey())
		settings = connector.SevdeskSettings{Tables: k.Sevdesk.GetTables(), Files: k.Sevdesk.GetFiles()}
	case *foundryv1.ConnectorConfig_Dealhub:
		d := k.Dealhub
		name, secret = "dealhub", strings.TrimSpace(d.GetClientSecret())
		settings = connector.DealhubSettings{Host: d.GetHost(), ClientID: d.GetClientId()}
	case *foundryv1.ConnectorConfig_Rest:
		name, secret = "rest", k.Rest.GetCredential()
		definition := []byte(k.Rest.GetDefinitionJson())
		var syntax *json.SyntaxError
		if errors.As(json.Unmarshal(definition, new(json.RawMessage)), &syntax) {
			return nil, connector.Source{}, false, status.Errorf(codes.InvalidArgument,
				"the REST definition is not valid JSON; check line %d", 1+bytes.Count(definition[:min(syntax.Offset, int64(len(definition)))], []byte("\n")))
		}
		settings = json.RawMessage(definition)
	case *foundryv1.ConnectorConfig_Apollo:
		name, settings, secret = "apollo", struct{}{}, strings.TrimSpace(k.Apollo.GetApiKey())
	case *foundryv1.ConnectorConfig_Ebay:
		e := k.Ebay
		// The secrets are one credential: all blank keep the stored one, and a part alone is refused by Prepare.
		name, secret = "ebay", connector.EbaySecret(e.GetClientSecret(), e.GetRefreshToken(), e.GetSigningPrivateKey(), e.GetSigningJwe())
		settings = connector.EbaySettings{ClientID: e.GetClientId(), HistoryStart: e.GetHistoryStart()}
	case *foundryv1.ConnectorConfig_SharepointServer:
		name, settings, secretless = foundrymodel.ConnectorKindSharePointServer,
			connector.SharePointServerSettings{Description: k.SharepointServer.GetDescription()}, true
	default:
		return nil, connector.Source{}, false, status.Error(codes.InvalidArgument, "config is required")
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		return nil, connector.Source{}, false, status.Errorf(codes.Internal, "encode connector settings: %v", err)
	}
	kind, err := catalog.KindFor(name, raw)
	if err != nil {
		return nil, connector.Source{}, false, status.Errorf(codes.InvalidArgument, "connector kind %q is not available", name)
	}
	return kind, connector.Source{Settings: raw, Secret: secret}, secretless, nil
}

func databaseSettings(c *foundryv1.DatabaseConnectorConfig) connector.DatabaseSettings {
	d := connector.DatabaseSettings{
		Host: c.GetHost(), Port: int(c.GetPort()), Database: c.GetDatabase(), User: c.GetUser(),
		Schema: c.GetSchema(), Tables: c.GetTables(), DisableTLS: c.GetDisableTls(), CA: c.GetCa(),
		CursorColumns: c.GetCursorColumns(),
	}
	if cdc := c.GetCdc(); cdc != nil {
		d.CDC = &connector.DatabaseCDC{Enabled: cdc.GetEnabled(), Publication: cdc.GetPublication(), ServerID: cdc.GetServerId()}
	}
	return d
}

var errUnknownConnectorKind = errors.New("unknown connector kind")

// configToProto rebuilds a config from stored settings alone, so a response
// can never carry a credential.
func configToProto(kind string, settings json.RawMessage) (*foundryv1.ConnectorConfig, error) {
	switch kind {
	case "mollie":
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Mollie{Mollie: &foundryv1.MollieConnectorConfig{}}}, nil
	case "stripe":
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Stripe{Stripe: &foundryv1.StripeConnectorConfig{}}}, nil
	case "workos":
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Workos{Workos: &foundryv1.WorkOSConnectorConfig{}}}, nil
	case "posthog":
		var p connector.PostHogSettings
		if err := json.Unmarshal(settings, &p); err != nil {
			return nil, err
		}
		out := &foundryv1.PostHogConnectorConfig{Region: p.Region, Host: p.Host, ProjectId: p.ProjectID, EventDays: int32(p.EventDays), Mode: p.Mode}
		if b := p.ExportBucket; b != nil {
			out.ExportBucket = &foundryv1.S3ConnectorConfig{Bucket: b.Bucket, Prefix: b.Prefix, Region: b.Region}
			if b.Role != nil {
				out.ExportBucket.Auth = &foundryv1.S3ConnectorConfig_Role{Role: &foundryv1.S3RoleAuth{RoleArn: b.Role.ARN}}
			}
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Posthog{Posthog: out}}, nil
	case "github":
		var g connector.GitHubSettings
		if err := json.Unmarshal(settings, &g); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Github{Github: &foundryv1.GitHubConnectorConfig{
			Repos: g.Repos, ReviewDays: int32(g.ReviewDays),
		}}}, nil
	case "linear":
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Linear{Linear: &foundryv1.LinearConnectorConfig{}}}, nil
	case "calcom":
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Calcom{Calcom: &foundryv1.CalcomConnectorConfig{}}}, nil
	case "granola":
		var g connector.GranolaSettings
		if err := json.Unmarshal(settings, &g); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Granola{Granola: &foundryv1.GranolaConnectorConfig{
			Transcripts: g.Transcripts,
		}}}, nil
	case "slack":
		var sl connector.SlackSettings
		if err := json.Unmarshal(settings, &sl); err != nil {
			return nil, err
		}
		out := &foundryv1.SlackConnectorConfig{HistoryDays: int32(sl.HistoryDays), Credential: &foundryv1.SlackConnectorConfig_BotToken{}}
		if sl.Credential == connector.SlackCredentialApp {
			out.Credential = &foundryv1.SlackConnectorConfig_HelixApp{HelixApp: &foundryv1.SlackAppCredential{}}
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Slack{Slack: out}}, nil
	case "notion":
		var n connector.NotionSettings
		if err := json.Unmarshal(settings, &n); err != nil {
			return nil, err
		}
		pages := foundryv1.NotionPages_NOTION_PAGES_UNSPECIFIED
		if n.Pages == connector.NotionDatabaseRows {
			pages = foundryv1.NotionPages_NOTION_PAGES_DATABASE_ROWS
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Notion{Notion: &foundryv1.NotionConnectorConfig{
			Tables: n.Tables, Pages: &pages,
		}}}, nil
	case "google":
		var g connector.GoogleSettings
		if err := json.Unmarshal(settings, &g); err != nil {
			return nil, err
		}
		out := &foundryv1.GoogleWorkspaceConnectorConfig{Subject: g.Subject, EventDays: int32(g.EventDays)}
		if g.Folders != nil {
			out.DriveFolders = &foundryv1.GoogleDriveFolders{FolderIds: g.Folders.IDs}
			if g.Folders.PDFSetPerFolder {
				out.DriveFolders.PdfSetPerFolder = &g.Folders.PDFSetPerFolder
			}
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Google{Google: out}}, nil
	case "databuddy":
		var d connector.DatabuddySettings
		if err := json.Unmarshal(settings, &d); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Databuddy{Databuddy: &foundryv1.DatabuddyConnectorConfig{
			WebsiteIds: d.WebsiteIDs, HistoryDays: int32(d.HistoryDays),
		}}}, nil
	case "attio":
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Attio{Attio: &foundryv1.AttioConnectorConfig{}}}, nil
	case "hubspot":
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Hubspot{Hubspot: &foundryv1.HubSpotConnectorConfig{}}}, nil
	case "postgres", "mysql", "sqlserver":
		var d connector.DatabaseSettings
		if err := json.Unmarshal(settings, &d); err != nil {
			return nil, err
		}
		db := &foundryv1.DatabaseConnectorConfig{
			Host: d.Host, Port: int32(d.Port), Database: d.Database, User: d.User, Schema: d.Schema,
			Tables: d.Tables, DisableTls: d.DisableTLS, Ca: d.CA, CursorColumns: d.CursorColumns,
		}
		if d.CDC != nil {
			db.Cdc = &foundryv1.DatabaseCDCConfig{Enabled: d.CDC.Enabled, Publication: d.CDC.Publication, ServerId: d.CDC.ServerID}
		}
		switch kind {
		case "postgres":
			return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Postgres{Postgres: db}}, nil
		case "sqlserver":
			return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Sqlserver{Sqlserver: db}}, nil
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Mysql{Mysql: db}}, nil
	case "snowflake":
		var s connector.SnowflakeSettings
		if err := json.Unmarshal(settings, &s); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Snowflake{Snowflake: &foundryv1.SnowflakeConnectorConfig{
			Account: s.Account, User: s.User, Role: s.Role, Warehouse: s.Warehouse, Database: s.Database,
			Schemas: s.Schemas, Tables: s.Tables, CursorColumns: s.CursorColumns,
		}}}, nil
	case "oracle":
		var o connector.OracleSettings
		if err := json.Unmarshal(settings, &o); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Oracle{Oracle: &foundryv1.OracleConnectorConfig{
			Host: o.Host, Port: int32(o.Port), ServiceName: o.ServiceName, User: o.User, Schemas: o.Schemas, Tables: o.Tables,
			DisableTls: o.DisableTLS, Ca: o.CA, ServerCertDn: o.ServerCertDN, CursorColumns: o.CursorColumns,
		}}}, nil
	case "databricks":
		var d connector.DatabricksSettings
		if err := json.Unmarshal(settings, &d); err != nil {
			return nil, err
		}
		c := &foundryv1.DatabricksConnectorConfig{WorkspaceUrl: "https://" + d.Host, WarehouseId: d.WarehouseID, Catalogs: d.Catalogs,
			Schemas: d.Schemas, Tables: d.Tables, CursorColumns: d.CursorColumns}
		if d.ClientID != "" {
			c.Auth = &foundryv1.DatabricksConnectorConfig_Oauth{Oauth: &foundryv1.DatabricksOAuth{ClientId: d.ClientID}}
		} else {
			c.Auth = &foundryv1.DatabricksConnectorConfig_Token{Token: &foundryv1.DatabricksTokenAuth{}}
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Databricks{Databricks: c}}, nil
	case "sap_hana":
		var h connector.SAPHanaSettings
		if err := json.Unmarshal(settings, &h); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_SapHana{SapHana: &foundryv1.SapHanaConnectorConfig{
			Host: h.Host, Port: int32(h.Port), User: h.User, Schemas: h.Schemas, Tables: h.Tables, DisableTls: h.DisableTLS, Ca: h.CA,
			CursorColumns: h.CursorColumns,
		}}}, nil
	case "bigquery":
		var s connector.BigQuerySettings
		if err := json.Unmarshal(settings, &s); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Bigquery{Bigquery: &foundryv1.BigQueryConnectorConfig{
			Project: s.Project, Datasets: s.Datasets, Tables: s.Tables, CursorColumns: s.CursorColumns,
		}}}, nil
	case "clickhouse":
		var s connector.ClickHouseSettings
		if err := json.Unmarshal(settings, &s); err != nil {
			return nil, err
		}
		var keys map[string]*foundryv1.ClickHouseKeyColumns
		for table, columns := range s.KeyColumns {
			if keys == nil {
				keys = map[string]*foundryv1.ClickHouseKeyColumns{}
			}
			keys[table] = &foundryv1.ClickHouseKeyColumns{Columns: columns}
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Clickhouse{Clickhouse: &foundryv1.ClickHouseConnectorConfig{
			Host: s.Host, Port: int32(s.Port), User: s.User, Databases: s.Databases, Tables: s.Tables,
			DisableTls: s.DisableTLS, Ca: s.CA, CursorColumns: s.CursorColumns, KeyColumns: keys,
		}}}, nil
	case "mongodb":
		var m connector.MongoDBSettings
		if err := json.Unmarshal(settings, &m); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Mongodb{Mongodb: &foundryv1.MongoDBConnectorConfig{
			ConnectionString: m.URI, Databases: m.Databases, Tables: m.Tables, CursorFields: m.CursorFields,
			SampleSize: int32(m.SampleSize), Ca: m.CA, ChangeStreams: m.ChangeStreams,
		}}}, nil
	case "s3":
		var s connector.S3Settings
		if err := json.Unmarshal(settings, &s); err != nil {
			return nil, err
		}
		c := &foundryv1.S3ConnectorConfig{Bucket: s.Bucket, Prefix: s.Prefix, Region: s.Region, Tables: s.Tables, WholeRecords: &s.WholeRecords}
		switch {
		case s.Role != nil:
			c.Auth = &foundryv1.S3ConnectorConfig_Role{Role: &foundryv1.S3RoleAuth{RoleArn: s.Role.ARN}}
		case s.Keys != nil:
			c.Auth = &foundryv1.S3ConnectorConfig_Keys{Keys: &foundryv1.S3KeyAuth{AccessKeyId: s.Keys.AccessKeyID, Endpoint: s.Keys.Endpoint}}
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_S3{S3: c}}, nil
	case foundrymodel.ConnectorKindEvents, foundrymodel.ConnectorKindClay:
		return eventsConfigToProto(kind, settings)
	case "salesforce":
		var sf connector.SalesforceSettings
		if err := json.Unmarshal(settings, &sf); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Salesforce{Salesforce: &foundryv1.SalesforceConnectorConfig{
			MyDomain: sf.MyDomain, ConsumerKey: sf.ConsumerKey,
		}}}, nil
	case "atlassian":
		var a connector.AtlassianSettings
		if err := json.Unmarshal(settings, &a); err != nil {
			return nil, err
		}
		c := &foundryv1.AtlassianConnectorConfig{SiteUrl: a.Site, Email: a.Email, Jira: a.Jira != nil, Confluence: a.Confluence != nil}
		if a.Jira != nil {
			c.ProjectKeys = a.Jira.Projects
		}
		if a.Confluence != nil {
			c.SpaceKeys = a.Confluence.Spaces
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Atlassian{Atlassian: c}}, nil
	case "microsoft365":
		var m connector.Microsoft365Settings
		if err := json.Unmarshal(settings, &m); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Microsoft365{Microsoft365: &foundryv1.Microsoft365ConnectorConfig{
			TenantId: m.TenantID, ClientId: m.ClientID, Sites: m.Sites, OneDrive: m.OneDrive, Teams: m.Teams,
		}}}, nil
	case "redshift":
		var r connector.RedshiftSettings
		if err := json.Unmarshal(settings, &r); err != nil {
			return nil, err
		}
		c := &foundryv1.RedshiftConnectorConfig{Host: r.Host, Port: int32(r.Port), Database: r.Database, Schema: r.Schema,
			Tables: r.Tables, CursorColumns: r.CursorColumns}
		switch {
		case r.Password != nil:
			c.Auth = &foundryv1.RedshiftConnectorConfig_Password{Password: &foundryv1.RedshiftPasswordAuth{User: r.Password.User}}
		case r.Role != nil:
			c.Auth = &foundryv1.RedshiftConnectorConfig_Role{Role: &foundryv1.RedshiftRoleAuth{RoleArn: r.Role.ARN}}
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Redshift{Redshift: c}}, nil
	case "powerbi":
		var p connector.PowerBISettings
		if err := json.Unmarshal(settings, &p); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Powerbi{Powerbi: &foundryv1.PowerBIConnectorConfig{
			TenantId: p.TenantID, ClientId: p.ClientID, Workspaces: p.Workspaces, Tables: p.Tables,
		}}}, nil
	case "convex":
		var c connector.ConvexSettings
		if err := json.Unmarshal(settings, &c); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Convex{Convex: &foundryv1.ConvexConnectorConfig{
			DeploymentUrl: c.URL, Tables: c.Tables,
		}}}, nil
	case "shopify":
		var s connector.ShopifySettings
		if err := json.Unmarshal(settings, &s); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Shopify{Shopify: &foundryv1.ShopifyConnectorConfig{
			Shop: s.Shop, ClientId: s.ClientID, HistoryStart: s.HistoryStart, Sales: s.Sales,
		}}}, nil
	case "klaviyo":
		var c connector.KlaviyoSettings
		if err := json.Unmarshal(settings, &c); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Klaviyo{Klaviyo: &foundryv1.KlaviyoConnectorConfig{
			HistoryStart: c.HistoryStart, EventMetricIds: c.EventMetricIDs, SegmentIds: c.SegmentIDs,
			ConversionMetricId: c.ConversionMetricID, PredictiveAnalytics: c.PredictiveAnalytics,
		}}}, nil
	case "meta_ads":
		var m connector.MetaAdsSettings
		if err := json.Unmarshal(settings, &m); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_MetaAds{MetaAds: &foundryv1.MetaAdsConnectorConfig{
			AdAccountIds: m.AdAccountIDs, HistoryStart: m.HistoryStart, ProductInsights: m.ProductInsights,
			ProductMonths: int32(m.ProductMonths), Breakdowns: m.Breakdowns, CatalogIds: m.CatalogIDs, MonthlyInvoices: m.MonthlyInvoices,
		}}}, nil
	case "google_ads":
		var g connector.GoogleAdsSettings
		if err := json.Unmarshal(settings, &g); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_GoogleAds{GoogleAds: &foundryv1.GoogleAdsConnectorConfig{
			LoginCustomerId: g.LoginCustomerID, CustomerIds: g.CustomerIDs, HistoryStart: g.HistoryStart, RecentDays: int32(g.RecentDays),
		}}}, nil
	case "microsoft_ads":
		var m connector.MicrosoftAdsSettings
		if err := json.Unmarshal(settings, &m); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_MicrosoftAds{MicrosoftAds: &foundryv1.MicrosoftAdsConnectorConfig{
			ClientId: m.ClientID, CustomerId: m.CustomerID, AccountId: m.AccountID, HistoryStart: m.HistoryStart,
		}}}, nil
	case "amazon_seller":
		var a connector.AmazonSellerSettings
		if err := json.Unmarshal(settings, &a); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_AmazonSeller{AmazonSeller: &foundryv1.AmazonSellerConnectorConfig{
			Region: a.Region, MarketplaceIds: a.MarketplaceIDs, ClientId: a.ClientID, HistoryStart: a.HistoryStart,
			ExtraTables: a.ExtraTables, ReportMonths: int32(a.ReportMonths),
		}}}, nil
	case "triple_whale":
		var tw connector.TripleWhaleSettings
		if err := json.Unmarshal(settings, &tw); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_TripleWhale{TripleWhale: &foundryv1.TripleWhaleConnectorConfig{ShopId: tw.ShopID, Currency: tw.Currency, Timezone: tw.Timezone, HistoryStart: tw.HistoryStart, Campaigns: tw.Campaigns, OrderCosts: tw.OrderCosts, AdBids: tw.AdBids, Reports: tw.Reports}}}, nil
	case "paypal":
		var p connector.PayPalSettings
		if err := json.Unmarshal(settings, &p); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Paypal{Paypal: &foundryv1.PayPalConnectorConfig{
			ClientId: p.ClientID, StartDate: p.StartDate, EndDate: p.EndDate,
		}}}, nil
	case "sevdesk":
		var sv connector.SevdeskSettings
		if err := json.Unmarshal(settings, &sv); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Sevdesk{Sevdesk: &foundryv1.SevdeskConnectorConfig{
			Tables: sv.Tables,
			Files:  sv.Files,
		}}}, nil
	case "dealhub":
		var d connector.DealhubSettings
		if err := json.Unmarshal(settings, &d); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Dealhub{Dealhub: &foundryv1.DealhubConnectorConfig{
			Host: d.Host, ClientId: d.ClientID}}}, nil
	case "rest":
		definition, err := connector.RESTDefinition(settings)
		if err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Rest{
			Rest: &foundryv1.RESTConnectorConfig{DefinitionJson: definition},
		}}, nil
	case "apollo":
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Apollo{Apollo: &foundryv1.ApolloConnectorConfig{}}}, nil
	case "ebay":
		var e connector.EbaySettings
		if err := json.Unmarshal(settings, &e); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Ebay{Ebay: &foundryv1.EbayConnectorConfig{
			ClientId: e.ClientID, HistoryStart: e.HistoryStart}}}, nil
	case foundrymodel.ConnectorKindSharePointServer:
		var sp connector.SharePointServerSettings
		if err := json.Unmarshal(settings, &sp); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_SharepointServer{SharepointServer: &foundryv1.SharePointServerConnectorConfig{
			Description: sp.Description,
		}}}, nil
	}
	return nil, fmt.Errorf("%w %q", errUnknownConnectorKind, kind)
}

// discoveryToProto is d as the API answers it, with maxRows, the most rows
// one table may hold (foundry.sync.max_rows_per_table).
func discoveryToProto(d connector.Discovery, maxRows int64) *foundryv1.ConnectorDiscovery {
	out := &foundryv1.ConnectorDiscovery{MaxBytes: d.MaxBytes, Warnings: d.Warnings, MaxRows: maxRows}
	for _, u := range d.Unavailable {
		if u.Reason == "" {
			out.Unavailable = append(out.Unavailable, u.Name)
			continue
		}
		out.Unavailable = append(out.Unavailable, u.Name+": "+u.Reason)
	}
	for _, t := range d.Tables {
		pt := &foundryv1.ConnectorTable{Name: t.Name, PrimaryKey: t.PrimaryKey, FileCount: int32(len(t.Files)), Problem: t.Problem,
			EstimatedRows: t.EstimatedRows}
		for _, f := range t.Files {
			pt.Format, pt.Bytes = f.Format.String(), pt.Bytes+f.Size
		}
		for _, row := range t.Preview {
			pt.Preview = append(pt.Preview, string(row))
		}
		for _, c := range t.Columns {
			pt.Columns = append(pt.Columns, &foundryv1.ConnectorColumn{Name: c.Name, Type: c.Type, Nullable: c.Nullable})
		}
		for _, fk := range t.ForeignKeys {
			referenced := fk.ReferencedTable // a table of another schema is named with it, never as one of the connection's
			if fk.ReferencedSchema != "" {
				referenced = fk.ReferencedSchema + "." + referenced
			}
			pt.ForeignKeys = append(pt.ForeignKeys, &foundryv1.ConnectorForeignKey{
				Column: fk.Column, ReferencedTable: referenced, ReferencedColumn: fk.ReferencedColumn,
			})
		}
		out.Tables = append(out.Tables, pt)
	}
	return out
}
