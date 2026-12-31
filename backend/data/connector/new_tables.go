package connector

// The kinds that take a new table into their cursor (NewTableFollower), by
// what makes it safe. A kind is listed once its Changes was read for it: one
// left out, such as one whose cursor holds state a table's first read must
// fill (Atlassian's trash, Slack's digests, Google's Drive tokens), reads
// every table in full when a table is added, as every kind once did. So does
// a FullReadResumer (Amazon Seller, Meta Ads): only that read keeps, on a
// retry, the tables an earlier attempt read, and its new tables may take
// several attempts.

// These hold a place for each table. Changes Resets a table it finds none
// for, and returns a cursor that holds one, taken before the call read
// anything.
func (*apolloKind) FollowsNewTables()      {}
func (*bigqueryKind) FollowsNewTables()    {}
func (*calcomKind) FollowsNewTables()      {}
func (*clickhouseKind) FollowsNewTables()  {}
func (*databricksKind) FollowsNewTables()  {}
func (*databuddyKind) FollowsNewTables()   {}
func (*ebayKind) FollowsNewTables()        {}
func (*githubKind) FollowsNewTables()      {}
func (*googleAdsKind) FollowsNewTables()   {}
func (*granolaKind) FollowsNewTables()     {}
func (*hubspotKind) FollowsNewTables()     {}
func (*klaviyoKind) FollowsNewTables()     {}
func (*linearKind) FollowsNewTables()      {}
func (*oracleKind) FollowsNewTables()      {}
func (*redshiftKind) FollowsNewTables()    {}
func (*salesforceKind) FollowsNewTables()  {}
func (*sapHanaKind) FollowsNewTables()     {}
func (*sevdeskKind) FollowsNewTables()     {}
func (*shopifyKind) FollowsNewTables()     {}
func (*snowflakeKind) FollowsNewTables()   {}
func (*sqlserverKind) FollowsNewTables()   {}
func (*tripleWhaleKind) FollowsNewTables() {}

// These do the same, or read a log whose one position every table shares:
// one the source had reached before Changes returned, and so before the new
// table is read in full.
func (*mongodbKind) FollowsNewTables()  {}
func (*mysqlKind) FollowsNewTables()    {}
func (*postgresKind) FollowsNewTables() {}

// These read one list of events for every table, up to the newest there is
// when Changes asks, before the new table's full read.
func (*stripeKind) FollowsNewTables() {}
func (*workosKind) FollowsNewTables() {}

// These hold each table's files, listed before the sync reads any.
func (*posthogKind) FollowsNewTables() {}
func (*s3Kind) FollowsNewTables()      {}
