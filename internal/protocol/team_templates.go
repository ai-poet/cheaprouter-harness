package protocol

// TeamTemplate describes the Bots to reuse by key or create, in member order.
type TeamTemplate struct {
	Key         string
	Name        string
	Description string
	Roles       []RoleProfile
}

// TeamTemplates returns fresh drafts for the bundled teams.
func TeamTemplates() []TeamTemplate {
	implement := RoleProfile{Key: "implement", Name: "Implementation", Description: "Implements scoped code changes cleanly within the assigned files.", Instructions: "Complete the assigned change within its scope, reusing existing abstractions. Report what changed and how you checked it.", Skills: []string{}}
	verify := RoleProfile{Key: "test", Name: "Verification", Description: "Runs targeted checks and reproduces regressions, reporting exact results.", Instructions: "Verify the change with the narrowest checks that cover it. Report exact commands, what passed and what failed, without changing implementation code.", Skills: []string{}}
	return []TeamTemplate{
		{Key: "research-squad", Name: "Research group", Description: "Explore a codebase and investigate supporting sources.", Roles: RoleTemplates()},
		{Key: "delivery-squad", Name: "Delivery group", Description: "Implement a change, review it, and test the result.", Roles: []RoleProfile{
			implement,
			{Key: "review", Name: "Code review", Description: "Reviews changes for correctness, edge cases and regressions, with evidence.", Instructions: "Review the change against the requested behavior. Report specific findings ordered by severity with file:line evidence, or state plainly that you found none.", ReadOnly: true, Skills: []string{}},
			verify,
		}},
		{Key: "bugfix-squad", Name: "Bug fix group", Description: "Find the cause of a bug, fix it, and prove the fix.", Roles: []RoleProfile{
			{Key: "debug", Name: "Debugging", Description: "Reproduces failures and traces them to a confirmed root cause.", Instructions: "Reproduce the reported failure, narrow it to a root cause with evidence, and propose the smallest fix. Do not edit code unless asked.", ReadOnly: true, Skills: []string{}},
			implement,
			verify,
		}},
	}
}
