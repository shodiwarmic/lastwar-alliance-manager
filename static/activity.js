// activity.js - Activity log page

const cfg = document.getElementById('page-config').dataset;
const IS_ADMIN = cfg.isAdmin === 'true';

// Choices.js instance — initialised in DOMContentLoaded
let userFilterChoices = null;

const ENTITY_LABELS = {
    starred_server:   'starred-mission server',
    starred_servers:  'starred-mission servers',
    schedule_translation: 'schedule image translation',
    member:           'member',
    alias:            'alias',
    user:             'user',
    prospect:         'prospect',
    ally:             'ally',
    agreement_type:   'agreement type',
    train_log:        'train log',
    eligibility_rule: 'eligibility rule',
    oc_category:      'OC category',
    oc_responsibility:'OC responsibility',
    oc_assignee:      'OC assignee',
    award_type:       'award type',
    awards:           'awards',
    file:             'file',
    file_tag:         'file tag',
    schedule:             'schedule',
    schedule_event:       'schedule event',
    schedule_event_type:  'schedule event type',
    server_event:         'server event',
    storm_assignments:'storm assignments',
    storm_config:     'storm config',
    storm_group:      'storm group',
    invite:           'invite',
    password_reset_link: 'password reset link',
    vs_points:        'VS points',
    vs_week_minimum:  'VS week minimum',
    donations:        'donations',
    donation_week_minimum: 'donation week minimum',
    power_records:    'power records',
    kill_count:       'Troop Kills',
    permissions:      'permissions',
    settings:              'settings',
    credentials:           'credentials',
    accountability_strike: 'accountability strike',
    strike_type:           'strike category',
    participation_board:   'participation board',
    participation_exception: 'participation excuse/dismissal',
    storm_attendance:      'storm attendance',
    season_attendance:     'season attendance',
    season_contributions:  'season contributions',
    season_rewards:        'season reward',
    season_mail:           'season mail',
    comms_template:        'Comms Template',
    comms_resource:        'Resource Link',
    season_config:         'season config',
    season_template:       'season template',
    season_trackable:      'season trackable',
    season_reward_tier:    'season reward tier',
    season_event:          'season event',
    season_faction:        'season faction',
    season_alliance:       'season alliance',
    season_land_config:    'season land settings',
    season_land_route:     'season land route',
    season_land_event:     'season land event',
    season_land_drop:      'season land drop',
    season_land_snapshot:  'season land snapshot',
    season_war_config:     'season war settings',
    season_opponent_observation: 'opponent observation',
    season_war:            'season war',
    season_faction_battle: 'faction battles',
    season_resource_observation: 'resource total',
    season_rank_cutoff:    'rank cutoff',
    season_trade_post:     'trade post',
    season_participation_event: 'season week event',
    season_exemption:      'season exemption',
    season_poll_review:    'war poll review',
    season_import:         'season import',
    poll_template:         'Poll Template',
    poll_instance:         'Poll',
    lastrank_sync:         'LastRank Sync',
    lastrank_review:       'LastRank Review',
    rank_preview:          'rank preview',
    update:                'update',
    vs_league_season:      'Duel League season',
    vs_league_week:        'Duel League week',
    external_alliance:     'external alliance',
};

const ENTITY_LABELS_PLURAL = {
    member:           'members',
    alias:            'aliases',
    user:             'users',
    prospect:         'prospects',
    ally:             'allies',
    agreement_type:   'agreement types',
    train_log:        'train logs',
    eligibility_rule: 'eligibility rules',
    oc_category:      'OC categories',
    oc_responsibility:'OC responsibilities',
    oc_assignee:      'OC assignees',
    award_type:       'award types',
    file:             'files',
    file_tag:         'file tags',
    storm_group:      'storm groups',
    vs_points:             'VS points',
    vs_week_minimum:       'VS week minimums',
    donation_week_minimum: 'donation week minimums',
    vs_league_season:      'Duel League seasons',
    vs_league_week:        'Duel League weeks',
    external_alliance:     'external alliances',
    power_records:         'power records',
    accountability_strike: 'accountability strikes',
    strike_type:           'strike categories',
    participation_board:   'participation boards',
    season_contributions:  'season contributions',
    season_rewards:        'season rewards',
    season_mail:           'season mail items',
    season_template:       'season templates',
    season_trackable:      'season trackables',
    season_reward_tier:    'season reward tiers',
    season_event:          'season events',
    poll_template:         'Poll Templates',
    poll_instance:         'Polls',
};

function entityLabel(type, count) {
    if (count > 1 && ENTITY_LABELS_PLURAL[type]) {
        return ENTITY_LABELS_PLURAL[type];
    }
    return ENTITY_LABELS[type] || type;
}

function formatRelativeTime(dateStr) {
    const date = new Date(dateStr + (dateStr.endsWith('Z') ? '' : 'Z'));
    const diffMs = Date.now() - date.getTime();
    const diffSec = Math.floor(diffMs / 1000);

    if (diffSec < 60)    return 'just now';
    if (diffSec < 3600)  return `${Math.floor(diffSec / 60)}m ago`;
    if (diffSec < 86400) return `${Math.floor(diffSec / 3600)}h ago`;
    if (diffSec < 604800) return `${Math.floor(diffSec / 86400)}d ago`;

    return date.toLocaleDateString(undefined, { month: 'short', day: 'numeric', year: 'numeric' });
}

function formatAbsoluteTime(dateStr) {
    const date = new Date(dateStr + (dateStr.endsWith('Z') ? '' : 'Z'));
    return date.toLocaleString(undefined, { hour12: false });
}

function buildDescription(entry) {
    const count = entry.entity_count;
    const label = entityLabel(entry.entity_type, count);

    if (count > 1) {
        // e.g. "created 3 OC categories"
        return { verb: entry.action, count, label, name: null };
    }
    return { verb: entry.action, count: 1, label, name: entry.entity_name };
}

function renderEntry(entry) {
    const row = document.createElement('div');
    row.className = 'activity-entry' + (entry.is_sensitive ? ' activity-entry--sensitive' : '');

    const actor = noTranslate(document.createElement('span'));
    actor.className = 'activity-entry__actor';
    actor.textContent = entry.username;

    const desc = buildDescription(entry);
    const text = document.createElement('span');
    text.className = 'activity-entry__text';

    const verbSpan = document.createElement('span');
    verbSpan.textContent = ' ' + desc.verb + ' ';

    const countSpan = document.createElement('span');
    if (desc.count > 1) {
        countSpan.textContent = desc.count + ' ';
    }

    const labelSpan = document.createElement('span');
    labelSpan.textContent = desc.label;

    text.appendChild(verbSpan);
    text.appendChild(countSpan);
    text.appendChild(labelSpan);

    if (desc.name) {
        const nameSpan = noTranslate(document.createElement('span'));
        nameSpan.className = 'activity-entry__name';
        nameSpan.textContent = ' "' + desc.name + '"';
        text.appendChild(nameSpan);
    }

    // Use updated_at for display (reflects batching window)
    const timeEl = document.createElement('span');
    timeEl.className = 'activity-entry__time';
    timeEl.textContent = formatRelativeTime(entry.updated_at);
    timeEl.title = formatAbsoluteTime(entry.updated_at);

    row.appendChild(actor);
    row.appendChild(text);
    row.appendChild(timeEl);

    if (entry.details) {
        const detailsEl = document.createElement('span');
        detailsEl.className = 'activity-entry__details activity-entry__details--collapsed';
        detailsEl.textContent = entry.details;

        const expandBtn = document.createElement('span');
        expandBtn.className = 'activity-entry__expand-btn';
        expandBtn.textContent = 'show more';
        expandBtn.style.display = 'none'; // hidden until we confirm truncation

        const toggle = () => {
            const collapsed = detailsEl.classList.contains('activity-entry__details--collapsed');
            detailsEl.classList.toggle('activity-entry__details--collapsed', !collapsed);
            detailsEl.classList.toggle('activity-entry__details--expanded', collapsed);
            expandBtn.textContent = collapsed ? 'show less' : 'show more';
        };
        detailsEl.addEventListener('click', toggle);
        expandBtn.addEventListener('click', toggle);

        row.appendChild(detailsEl);
        row.appendChild(expandBtn);

        // Reveal the toggle only when the text is genuinely clamped
        requestAnimationFrame(() => {
            if (detailsEl.scrollWidth > detailsEl.clientWidth || detailsEl.scrollHeight > detailsEl.clientHeight) {
                expandBtn.style.display = '';
            } else {
                // Not truncated — remove collapsed styling so full text shows
                detailsEl.classList.remove('activity-entry__details--collapsed');
            }
        });
    }

    if (IS_ADMIN && entry.is_sensitive) {
        const badge = document.createElement('span');
        badge.className = 'activity-entry__badge';
        badge.textContent = 'sensitive';
        row.appendChild(badge);
    }

    return row;
}

function populateUserFilter(entries) {
    if (!userFilterChoices) return;
    const seen = new Set();
    const userOpts = [];
    entries.forEach(e => {
        if (!seen.has(e.username)) {
            seen.add(e.username);
            userOpts.push({ value: e.user_id != null ? String(e.user_id) : '', label: e.username });
        }
    });
    userFilterChoices.setChoices(
        [{ value: '', label: 'All users', placeholder: true }, ...userOpts],
        'value', 'label', true
    );
}

let allEntries = [];
let userFilterPopulated = false;

async function loadActivity() {
    const list = document.getElementById('activity-list');
    const limit = document.getElementById('limit-select').value;
    const userID = document.getElementById('user-filter').value;
    const showSensitive = IS_ADMIN
        ? document.getElementById('sensitive-toggle').checked
        : false;

    let url = `/api/activity?limit=${limit}`;
    if (userID) url += `&user_id=${userID}`;

    try {
        const res = await fetch(url);
        if (!res.ok) throw new Error('Request failed');
        const entries = await res.json();

        allEntries = entries;

        if (!userFilterPopulated) {
            populateUserFilter(entries);
            userFilterPopulated = true;
        }

        list.replaceChildren();

        const filtered = IS_ADMIN && !showSensitive
            ? entries.filter(e => !e.is_sensitive)
            : entries;

        if (!filtered.length) {
            const msg = document.createElement('p');
            msg.className = 'empty-msg';
            msg.textContent = 'No activity found.';
            list.appendChild(msg);
            return;
        }

        filtered.forEach(entry => list.appendChild(renderEntry(entry)));
    } catch {
        list.replaceChildren();
        const msg = document.createElement('p');
        msg.className = 'error-msg';
        msg.textContent = 'Failed to load activity log.';
        list.appendChild(msg);
    }
}

document.addEventListener('DOMContentLoaded', () => {
    userFilterChoices = noTranslateChoices(new Choices('#user-filter', {
        searchEnabled: true, searchPlaceholderValue: 'Search…',
        itemSelectText: '', shouldSort: false,
    }));

    loadActivity();

    document.getElementById('limit-select').addEventListener('change', () => {
        userFilterPopulated = false;
        userFilterChoices.setChoices(
            [{ value: '', label: 'All users', placeholder: true }],
            'value', 'label', true
        );
        loadActivity();
    });

    document.getElementById('user-filter').addEventListener('change', loadActivity);

    if (IS_ADMIN) {
        document.getElementById('sensitive-toggle').addEventListener('change', () => {
            // Filter client-side — no re-fetch needed
            const list = document.getElementById('activity-list');
            const showSensitive = document.getElementById('sensitive-toggle').checked;
            const filtered = showSensitive ? allEntries : allEntries.filter(e => !e.is_sensitive);

            list.replaceChildren();
            if (!filtered.length) {
                const msg = document.createElement('p');
                msg.className = 'empty-msg';
                msg.textContent = 'No activity found.';
                list.appendChild(msg);
                return;
            }
            filtered.forEach(entry => list.appendChild(renderEntry(entry)));
        });
    }
});
