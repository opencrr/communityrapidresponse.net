/**
 * About page
 * Explains who built the platform, the privacy model, and design philosophy.
 */

/**
 * Render the about page
 * @param {HTMLElement} container - Container element to render into
 */
export async function render(container) {
    container.innerHTML = `
        <div class="page">
            <div class="help-content">
                <div class="page__header">
                    <h1 class="page__title">About Community Rapid Response</h1>
                </div>

                <section class="help-section">
                    <h2>About</h2>
                    <p>
                        My name is Brian. I'm a software engineer living on Whidbey Island,
                        Washington. I spend my days
                        building and operating production infrastructure at scale. I built
                        Community Rapid Response because I believe strong, connected communities
                        are critically important for our future &mdash; and the tools to build
                        them shouldn't require giving up your privacy.
                    </p>
                    <p>
                        The importance of community is something I've been slowly growing to
                        understand, living on a small island where knowing your neighbors isn't
                        optional &mdash; it's how things get done. When the power goes out, when
                        a storm hits, when someone needs help, it's the people nearby who show
                        up first. My town was actually founded in 1900 as a free-land colony,
                        built on the idea that community works best when it's accessible to
                        everyone. That spirit stuck around.
                    </p>
                    <p>
                        More immediately, I've been inspired by the rapid response groups that
                        have organized across Minnesota and other places over the past year
                        &mdash; neighbors physically showing up to protect neighbors, communities
                        stepping in where institutions weren't enough or weren't trusted. That
                        kind of organizing depends on people being able to find each other
                        quickly and trust that the people in the group are who they say they are.
                    </p>
                    <p>
                        Too many companies capitalize on our private lives in exchange for
                        things that may or may not actually benefit us. I'm funding this out
                        of my own pocket because I think this work matters, and because I don't
                        want this platform to be one more thing that profits from your data.
                        Every design decision here
                        &mdash; the postcards, the vouching, the limits on what we keep &mdash; exists
                        to protect the people doing the hard work of building community.
                    </p>
                </section>

                <section class="help-section">
                    <h2>Your Privacy</h2>
                    <div class="help-highlight">
                        <h3>We never store your address</h3>
                        <p>
                            When you verify, your address exists in our server's memory only long
                            enough to find your region and mail you a postcard. We send it to Mapbox
                            to find your region and to Lob to check it and mail the postcard, then we
                            discard it. It is never written to our database, so our administrators
                            cannot look it up there.
                        </p>
                    </div>

                    <div class="help-highlight">
                        <h3>Our mailing provider keeps a copy</h3>
                        <p>
                            Lob, which mails the postcards, keeps addresses under its own data retention
                            policy. <a href="https://help.lob.com/resources/data-retention" target="_blank" rel="noopener noreferrer">Read Lob's policy</a>.
                            Lob had the strongest privacy policy I could find among physical mailing services, but
                            I want to be upfront about this limitation. If you know of a mailing provider with a
                            better privacy policy, please let me know at <a href="mailto:admin@communityrapidresponse.net">admin@communityrapidresponse.net</a>.
                        </p>
                    </div>

                    <h3>What we do store</h3>
                    <ul class="help-list">
                        <li>Your username and email (for login and notifications)</li>
                        <li>Which regions you have verified an address in, and which groups you belong to, with your role in each</li>
                        <li>Vouches you give and receive inside a group</li>
                        <li>Your encryption public key, and a backup of your private key that is encrypted with your password</li>
                        <li>Records of security and admin actions (an audit log, including IP address and browser details)</li>
                    </ul>

                    <h3>If you delete your account</h3>
                    <p>
                        You can delete your account from your profile. Your account, your group memberships
                        and the vouches you gave or received are deleted. A few things remain. If a group
                        banned you, the ban is kept for a limited time, without its reason, as a one-way
                        fingerprint of your email address, so it applies again if you register with the same
                        address. If the platform blocked you, we keep a minimal record with the same kind of
                        fingerprint to enforce the block. Audit records of actions you took stay for a limited
                        time, without your name or IP address. Groups, chats and resources you created stay
                        with their group. Copies remain in database backups until those backups expire.
                    </p>
                </section>

                <section class="help-section">
                    <h2>Open Source</h2>
                    <p>
                        Community Rapid Response is open source under the
                        <a href="https://opensource.org/licenses/MIT" target="_blank" rel="noopener noreferrer">MIT License</a>.
                        You can view, audit, and contribute to the source code on
                        <a href="https://github.com/opencrr/communityrapidresponse.net" target="_blank" rel="noopener noreferrer">GitHub</a>.
                        Transparency is a core value of this project &mdash; you shouldn't have to
                        trust our word about how your data is handled when you can read the code yourself.
                    </p>
                </section>

                <section class="help-section">
                    <h2>How We Protect You</h2>
                    <p>
                        Every verification and governance mechanism on this platform was chosen
                        to protect the people using it. Here's why we made the choices we did.
                    </p>

                    <div class="help-cards">
                        <div class="help-card">
                            <h3>Why groups, not the platform, decide trust</h3>
                            <p>
                                The platform checks one fact: that you live where you say you do. It does
                                not vet people or endorse groups. Each group decides who joins, and trusted
                                members and admins vouch for others inside the group to unlock its more
                                sensitive chats. A real neighbor can still be a bad actor, and no verification
                                system changes that.
                            </p>
                        </div>
                        <div class="help-card">
                            <h3>Why vouching comes first</h3>
                            <p>
                                Vouching is the first step to joining a community because it puts
                                a human gate on access. Anyone can send themselves a postcard, but
                                a vouch means an actual person in the community recognizes you.
                                By requiring community trust before granting any access to Signal
                                groups, we prevent bad actors from seeing group invite links before
                                anyone in the community has vetted them.
                            </p>
                        </div>
                        <div class="help-card">
                            <h3>Why postcards?</h3>
                            <p>
                                A physical postcard is one of the simplest ways to prove someone
                                can receive mail at an address, without us needing to store that
                                address. Digital verification methods (IP geolocation, phone GPS)
                                are easy to fake and invasive to collect. A postcard leaves no
                                digital trail in our system. Anyone with an account can request one.
                            </p>
                        </div>
                        <div class="help-card">
                            <h3>Why shared chats need every group</h3>
                            <p>
                                When connected groups want a shared Signal chat, an admin from each group
                                must approve it, and one decline stops it. Inside a single group, any admin
                                can add chats and edit or delete resources, so choose admins carefully.
                            </p>
                        </div>
                        <div class="help-card">
                            <h3>Why Signal?</h3>
                            <p>
                                Signal provides end-to-end encryption, meaning your conversations
                                are private even from us. By keeping conversations in Signal
                                rather than building our own chat, your messages stay on
                                infrastructure designed for privacy from the ground up.
                                If this platform ever disappears, your Signal groups keep working.
                            </p>
                        </div>
                    </div>
                </section>
            </div>
        </div>
    `;
}

/**
 * Cleanup when leaving the page
 */
export function cleanup() {
    // No cleanup needed for static content
}

export default { render, cleanup };
