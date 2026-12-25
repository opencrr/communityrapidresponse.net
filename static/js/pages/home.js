export function render(container) {
    container.innerHTML = `
        <section class="landing-hero">
            <h1>Choose who sees your Signal invite links.</h1>
            <p class="eyebrow">Infrastructure for organizers</p>
            <p class="lead">Community Rapid Response helps you organize Signal groups in your area. People can confirm an address with a mailed postcard, and group admins set who can see each invite link here.</p>
            <div class="actions">
                <a href="/register" class="btn btn--primary btn--lg" data-link>Get started</a>
                <a href="/login" class="btn btn--secondary btn--lg" data-link>Log in</a>
            </div>
            <p class="disclaimer">We don't run groups. Joining one takes an invitation, not a verified address; chats limited to residents need both.</p>
        </section>

        <section class="landing-steps">
            <h2>How it works</h2>
            <ol>
                <li>
                    <strong>Verify an address.</strong>
                    <p>Request a postcard. It carries a one-time code; enter it and you are verified for that area. We don't write your street address to our database.</p>
                </li>
                <li>
                    <strong>Start or join a group.</strong>
                    <p>Anyone with a verified address can start a group in that area. By default it becomes active when 3 members with a verified address have joined, counting the person who started it, and those founding members become its admins. People join with an invite link or an invitation from a member, and don't need a verified address to do so. Groups are independent: several can work in the same area, listed or unlisted.</p>
                </li>
                <li>
                    <strong>Set a rule for each chat.</strong>
                    <p>An admin gives each Signal chat an access rule: Open, Resident, Member, Trusted or Admin only. Open links are not encrypted, and any signed-in user who can see the group can see them. Links under the other rules are stored encrypted for the members the rule allows, and we check the rule again before giving anyone the link. Resident means a member verified in the group's area. The conversations stay in Signal.</p>
                </li>
            </ol>
        </section>

        <section class="landing-verify">
            <h2>What we verify, and what we don't</h2>
            <div class="two-column">
                <div>
                    <h3>We verify:</h3>
                    <p>that a person who asked for a postcard entered the code we mailed to an address in that area.</p>
                </div>
                <div>
                    <h3>We don't:</h3>
                    <p>verify, endorse or rank groups. A group's name, description and claims come from its organizers, not from us.</p>
                </div>
            </div>
        </section>

        <section class="landing-limits">
            <h2>What this does not protect against</h2>
            <p class="lead">No tool makes a group safe on its own. Here is where this one stops.</p>
            <ul>
                <li><strong>Someone in your area who is working against you.</strong> A postcard shows that a person could get mail at an address, not that they live there or mean well.</li>
                <li><strong>Trusted members or admins who vouch in bad faith.</strong> Vouching inside a group is only as good as the people doing it.</li>
                <li><strong>A member's compromised phone.</strong> Whoever controls a member's phone can see what that member sees.</li>
                <li><strong>Signal metadata, and anything shared outside the platform.</strong> We control only who sees an invite link here; we cannot stop someone sharing it, and we cannot see or protect what happens in the chat.</li>
            </ul>
            <p class="closing">If this platform disappears, your Signal groups keep working. We only control who sees the invite link here.</p>
        </section>

        <section class="landing-privacy">
            <h2>Your address and your data</h2>
            <ul>
                <li>We do not write your street address to our database. Our mailing provider receives your full address, to check it and mail the card. Mapbox receives your street, city, state and ZIP code, but not the separate apartment or unit field, to find your area. If your area is new to the platform, we may also look up place names, such as your city and state, with OpenStreetMap. Each service handles what it receives under its own policy.</li>
                <li>What we keep includes: your username and email, a hash of your password, two-factor login data, the areas you verified, your groups and activity in them, and security logs with IP address and browser details, kept for 90 days. We also keep a backup of your private encryption key, encrypted using your password. Your browser also keeps a copy. Logging out removes it; closing the page or letting your session expire may not.</li>
                <li>Open source: the application's code is public. <a href="https://github.com/opencrr/communityrapidresponse.net" target="_blank" rel="noopener noreferrer" data-link>Read the code</a>. Then <a href="/about" data-link>How we handle your data</a> and <a href="/privacy" data-link>Privacy policy</a>.</li>
            </ul>
        </section>

        <section class="landing-operator">
            <h2>Who runs this</h2>
            <p>Built and paid for by Brian, a software engineer on Whidbey Island, Washington. No ads, no investors, and nothing here makes money from your data. <a href="/about" data-link>Read why I built it</a>.</p>
        </section>

        <section class="landing-cta">
            <h2>Ready when you are.</h2>
            <div class="actions">
                <a href="/register" class="btn btn--primary btn--lg" data-link>Get started</a>
                <a href="/help" class="btn btn--secondary btn--lg" data-link>Read the help pages</a>
            </div>
        </section>
    `;
}

export function cleanup() {
}

export default { render, cleanup };
