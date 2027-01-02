# Changelog

### Migration note

**0.8.0 — semantic search and `index_rebuild` are removed.** The `search` MCP tool no longer accepts `mode` or `use_semantic`: a call passing either now fails with an error naming the removal, instead of silently returning keyword results it did not ask for. The `index_rebuild` MCP tool is gone — `reindex` covers it, with `full: true` for the whole rebuild (`cartographer reindex --full` from the CLI). The server's `--ollama` flag is removed too; a stale `search:` block in `config.yaml` and the `CARTOGRAPHER_OLLAMA`/`CARTOGRAPHER_OLLAMA_MODEL` variables are ignored rather than fatal, so an un-updated configuration does not take the server down. Search is FTS5 keyword search only, and an existing SQLite index keeps working: its embedding table is no longer created or read, and no reindex is required.

**0.7.0 — `cartographer kb create <name>` requires an explicit remote decision**: pass `--remote <url>` to attach an empty repository as the KB's `origin` and push the initial commit to it, or `--no-remote` to keep the previous behaviour and create a local-only KB. Without either flag the command exits 2. Scripted invocations must be updated; `--no-remote` restores exactly what they did before.

KB histories with commits authored as `cartographer <cartographer@localhost>` may need a manual author rewrite before a forge with author push rules accepts the first push.

## [0.34.0](https://github.com/BeppeTemp/cartographer/compare/v0.33.1...v0.34.0) (2027-01-02)


### ⚠ BREAKING CHANGES

* **client:** workspace bind takes --instructions local|tracked|none and defaults to local
* **client:** the default of `workspace bind` changes to `local`; bindings stored before keep `tracked` until re-bound.
* a kind: client token without secrets: allow holds no secret authority and sees no secret file
* the rules of a kind: client token now default to secrets: none, read rules included; write secrets: allow on the role rules that need secrets (while on 0.33, once every replica runs it) before upgrading.

### Features

* a change of auth.resource_metadata applies without a restart ([5c91555](https://github.com/BeppeTemp/cartographer/commit/5c9155587c5fdf6a644993628e8be88aaa71061e))
* a client token holds no secrets unless a rule says secrets: allow ([f7e8a15](https://github.com/BeppeTemp/cartographer/commit/f7e8a154adea34c8560877c18dbaeb7525a10778))
* a grants hook point and the group_grants config key ([24b2bda](https://github.com/BeppeTemp/cartographer/commit/24b2bdaf5d639344a44030be87e4eb408a6b9196))
* a kind: client token without secrets: allow holds no secret authority and sees no secret file ([f7e8a15](https://github.com/BeppeTemp/cartographer/commit/f7e8a154adea34c8560877c18dbaeb7525a10778))
* a person's permissions can come from an external grants source and the group-name convention ([91fdfec](https://github.com/BeppeTemp/cartographer/commit/91fdfec189e3f79d7326aac5100bc34f1b8f91d3))
* **atlas:** a plugin page receives the partial text of a tool as it is produced ([b0c6509](https://github.com/BeppeTemp/cartographer/commit/b0c65091f558bdf53357839a8340bf360a67f1ad))
* **atlas:** a plugin's page cancels a call it started ([69e199b](https://github.com/BeppeTemp/cartographer/commit/69e199bc8b86531bf37a766281ea4d648a0a89c3))
* **atlas:** Activity and a page's history show the token beside the author ([0a02c43](https://github.com/BeppeTemp/cartographer/commit/0a02c4319ff16a06ca87cb14f4cf633e1ca43e3b))
* **atlas:** the page cancels a call with {id, cancel: true} ([69e199b](https://github.com/BeppeTemp/cartographer/commit/69e199bc8b86531bf37a766281ea4d648a0a89c3)), refs [#2948](https://github.com/BeppeTemp/cartographer/issues/2948)
* **atlas:** the page receives {id, partial} messages while a tool runs ([b0c6509](https://github.com/BeppeTemp/cartographer/commit/b0c65091f558bdf53357839a8340bf360a67f1ad)), refs [#2949](https://github.com/BeppeTemp/cartographer/issues/2949)
* **atlas:** the Plugins tab shows the newer version a plugin's source has ([69700c1](https://github.com/BeppeTemp/cartographer/commit/69700c1dd030767845773488d7c28778dc3fb64b)), refs [#2981](https://github.com/BeppeTemp/cartographer/issues/2981)
* **atlas:** the rail shows what a Map is for ([a0d86d5](https://github.com/BeppeTemp/cartographer/commit/a0d86d5be28500e27f9a3de27f74adfc3e0a8806)), refs [#2964](https://github.com/BeppeTemp/cartographer/issues/2964)
* auth.proxy_identity.group_grants switches the convention on and group_roles may be empty with a grants source ([24b2bda](https://github.com/BeppeTemp/cartographer/commit/24b2bdaf5d639344a44030be87e4eb408a6b9196))
* auth.resource_metadata names the public address and the authorization servers ([5c91555](https://github.com/BeppeTemp/cartographer/commit/5c9155587c5fdf6a644993628e8be88aaa71061e))
* **client:** a KB name says its server when two servers serve the same name ([483def5](https://github.com/BeppeTemp/cartographer/commit/483def546eed0aa0fa766868d5018baa38868522))
* **client:** a skill can require a program on the client's PATH with requires: bin:&lt;name&gt; ([ff484dc](https://github.com/BeppeTemp/cartographer/commit/ff484dc8712d5be2d798e39365c470069374c688))
* **client:** a token and a bare binding follow only their own server ([4a9a409](https://github.com/BeppeTemp/cartographer/commit/4a9a409dd48701d4fe1b8a51e90be936f5ede10d))
* **client:** a tree of KBs can take in KBs of other groups and be bound to a folder ([90623cd](https://github.com/BeppeTemp/cartographer/commit/90623cdc909edc87ff1650a10535fc8bb2ae3486))
* **client:** a write, a local command and status never pick a server on their own ([b9d8caf](https://github.com/BeppeTemp/cartographer/commit/b9d8cafd5eac3318fc22e77296cc9868a83d3cbe))
* **client:** an unresolved folder key says what to ask and what to run ([95c230f](https://github.com/BeppeTemp/cartographer/commit/95c230f81b0ae6d19cd81e15b430e634cb063134))
* **client:** cartographer status names a KB added to a mounted tree ([e139e9b](https://github.com/BeppeTemp/cartographer/commit/e139e9b1ff55802e71bff7a80acf5328084e2383))
* **client:** cartographer status says since when a Surveyor fails and what to do ([7cbf035](https://github.com/BeppeTemp/cartographer/commit/7cbf0357c3a782db1df51f522c3344f0ddfaeb8c))
* **client:** connect and workspace bind take a server ([f336252](https://github.com/BeppeTemp/cartographer/commit/f33625241a5b342c84025150ed4785e4d103d0f4))
* **client:** disconnect and reconnect take a server, and a server that left the list leaves nothing ([d878a21](https://github.com/BeppeTemp/cartographer/commit/d878a21a7c020b04175c9eedd564d7152d8ea276))
* **client:** doctor checks every server of the list ([a6ef7fe](https://github.com/BeppeTemp/cartographer/commit/a6ef7fe409471c371a7369466ee11e02ceccb338))
* **client:** each server of the list has its own token variable, CA file and KB options ([f687b43](https://github.com/BeppeTemp/cartographer/commit/f687b4382d6535abc299866b6e9094b8783ee4cd))
* **client:** flag an instructions block in a tracked file with the command that moves it ([615bdd2](https://github.com/BeppeTemp/cartographer/commit/615bdd29db10fccb90a6629ece9ebc4387680cbb))
* **client:** kb clone --tree --dry-run lists the KBs a KB groups, at any depth, and which ones you can read ([213dfb4](https://github.com/BeppeTemp/cartographer/commit/213dfb45b1a39d535bdf2567c60e7b295d486a95))
* **client:** kb clone --tree --include mounts a grouped KB that lives on another host or group ([90623cd](https://github.com/BeppeTemp/cartographer/commit/90623cdc909edc87ff1650a10535fc8bb2ae3486))
* **client:** kb clone --tree --workspace binds a folder to the root, with the KBs below it read-only ([90623cd](https://github.com/BeppeTemp/cartographer/commit/90623cdc909edc87ff1650a10535fc8bb2ae3486))
* **client:** kb clone --tree mounts a KB and the KBs it groups that you can reach ([02d952d](https://github.com/BeppeTemp/cartographer/commit/02d952d0c13a73e61e71df0d53330cecb41968ce))
* **client:** keep each server's tokens, bindings and names apart as the list changes ([46c909d](https://github.com/BeppeTemp/cartographer/commit/46c909dd97fbbb03f45eef848107955381b8cc54))
* **client:** no server answers, blocks or widens for another in the bridge ([0006972](https://github.com/BeppeTemp/cartographer/commit/000697288d9e8dfde3ad1acf254f01937e41ac97))
* **client:** one server left, or a second one added, keeps what a KB name stored ([e6e758b](https://github.com/BeppeTemp/cartographer/commit/e6e758b675d62c055355cd1e798f8c38b2bde511))
* **client:** paths and resolve say which client file they read ([f08c206](https://github.com/BeppeTemp/cartographer/commit/f08c206d3959e70ab9acd2a6a2f145355280c8fd)), refs [#2967](https://github.com/BeppeTemp/cartographer/issues/2967) [#2456](https://github.com/BeppeTemp/cartographer/issues/2456)
* **client:** reconnect keeps a copy of hand-edited artifacts before rebuilding them ([13a4ab0](https://github.com/BeppeTemp/cartographer/commit/13a4ab03fe9e33fae9f579cce066ff4133ef013c)), refs [#2973](https://github.com/BeppeTemp/cartographer/issues/2973)
* **client:** requires takes bin:&lt;name&gt;, judged by exec.LookPath on the client and unverified on the server ([ff484dc](https://github.com/BeppeTemp/cartographer/commit/ff484dc8712d5be2d798e39365c470069374c688)), refs [#2965](https://github.com/BeppeTemp/cartographer/issues/2965)
* **client:** setup offers a tree of KBs and status names a KB added to it ([e139e9b](https://github.com/BeppeTemp/cartographer/commit/e139e9b1ff55802e71bff7a80acf5328084e2383))
* **client:** setup offers to mount the KBs that the first KB groups ([e139e9b](https://github.com/BeppeTemp/cartographer/commit/e139e9b1ff55802e71bff7a80acf5328084e2383))
* **client:** status, the settings report and the tray show every server ([b0eed4e](https://github.com/BeppeTemp/cartographer/commit/b0eed4e0c1a3a6f1d9618a4f164ab6cd45c65aa5))
* **client:** sync follows every server of the list ([558e739](https://github.com/BeppeTemp/cartographer/commit/558e7399e633476e81a390ffff7187a283475905))
* **client:** sync keeps a copy of a hand-edited skill, agent or hook before rewriting it ([a92c329](https://github.com/BeppeTemp/cartographer/commit/a92c329daaa37557406a96c658cc8f6f524b9b07)), refs [#2973](https://github.com/BeppeTemp/cartographer/issues/2973)
* **client:** sync pulls each server and merges the KBs under qualified names ([2c86638](https://github.com/BeppeTemp/cartographer/commit/2c86638b181efaa6405262a4b90f1c8de761f903))
* **client:** sync, paths list and resolve ask the question and name the command of each unresolved key; the skipped MCP line and mcp exec name the command ([95c230f](https://github.com/BeppeTemp/cartographer/commit/95c230f81b0ae6d19cd81e15b430e634cb063134)), refs [#2967](https://github.com/BeppeTemp/cartographer/issues/2967) [#2456](https://github.com/BeppeTemp/cartographer/issues/2456)
* **client:** tell the user when an installed plugin has a newer version at its source ([#3013](https://github.com/BeppeTemp/cartographer/issues/3013)) ([a63ed26](https://github.com/BeppeTemp/cartographer/commit/a63ed26d2b1456504defef1676fb8ed1457a649d))
* **client:** the client file can hold a list of servers ([2db3d2a](https://github.com/BeppeTemp/cartographer/commit/2db3d2a4abfdbf2649cfe818a8b84144a7cc7305))
* **client:** the client keeps a cache and a token file for each server ([f6c94db](https://github.com/BeppeTemp/cartographer/commit/f6c94db0323ef1109689cc5d6d013aaaff04a323))
* **client:** the first sync rewrites the single-server form into the servers list ([0aef3bc](https://github.com/BeppeTemp/cartographer/commit/0aef3bc8519b5fa018d24df977ceb170f7796899))
* **client:** the instructions block and three skills tell the agent to ask once, set, sync and resolve ([95c230f](https://github.com/BeppeTemp/cartographer/commit/95c230f81b0ae6d19cd81e15b430e634cb063134))
* **client:** the KB commands, call and watch reach the server that serves the KB ([fa8e9c8](https://github.com/BeppeTemp/cartographer/commit/fa8e9c8d3d44862e8d6aa77f4fbcee552eb68a5e))
* **client:** the stdio bridge reaches the server that serves the KB ([b0c0f35](https://github.com/BeppeTemp/cartographer/commit/b0c0f357501d0937e49b5d4c6afd8f3b077c3839))
* **client:** the tray icon shows when a Surveyor stops working ([3dfea17](https://github.com/BeppeTemp/cartographer/commit/3dfea17c6389db81e6029acda21a56d316f4a978))
* **client:** workspace bind keeps the instructions block out of versioned files by default ([3609543](https://github.com/BeppeTemp/cartographer/commit/3609543a3a8a1f9a3987e051d04fdb9445cbdad5))
* **client:** workspace bind takes --instructions local|tracked|none and defaults to local ([3609543](https://github.com/BeppeTemp/cartographer/commit/3609543a3a8a1f9a3987e051d04fdb9445cbdad5))
* **deploy:** git.identities_only is refused at start without a usable git.identities.default ([007f9c1](https://github.com/BeppeTemp/cartographer/commit/007f9c17b66e26617bb1ae1591dbb92f1abf72d5))
* **kb:** a KB declares its language in settings.yaml ([dc9ea6e](https://github.com/BeppeTemp/cartographer/commit/dc9ea6eacb6266ed29bbc2a150381302ab7db00e))
* **kb:** a registry entry grants its roles access to the KB it creates ([6ed0862](https://github.com/BeppeTemp/cartographer/commit/6ed08629651a783c2f63e42dd67010c4d5179558))
* **kb:** a registry key names the KB that lists the KBs the server serves ([09947df](https://github.com/BeppeTemp/cartographer/commit/09947dfd082651e52a1c379ab48a06ed432736ae))
* **kb:** a restart and a silent remote do not undo the registry ([eeb3fa9](https://github.com/BeppeTemp/cartographer/commit/eeb3fa956cec076290a2898c1b8325650cdb4271))
* **kb:** a Surveyor whose runs fail is named by /health and cartographer status ([7cbf035](https://github.com/BeppeTemp/cartographer/commit/7cbf0357c3a782db1df51f522c3344f0ddfaeb8c))
* **kb:** one function decides what each entry of the KB registry asks of the server ([0cd8b63](https://github.com/BeppeTemp/cartographer/commit/0cd8b633d5039b0ffeed3c736dd1b223c47f7b89))
* **kb:** RetargetLinksToKB turns links to a moved page into cross-KB links ([b5cd78f](https://github.com/BeppeTemp/cartographer/commit/b5cd78f29a1c7321a560a19a99a62c100a30fb55)), refs [#2962](https://github.com/BeppeTemp/cartographer/issues/2962)
* **kb:** the registry KB drives the mounted set ([9b0f7a8](https://github.com/BeppeTemp/cartographer/commit/9b0f7a8edf0750a0f1eb595767bca00c28ec7fbf))
* **kb:** the registry key and the entry model of a KB registry ([09947df](https://github.com/BeppeTemp/cartographer/commit/09947dfd082651e52a1c379ab48a06ed432736ae))
* **kb:** the server scaffolds a registry KB on an empty remote with the code of kb create ([8366592](https://github.com/BeppeTemp/cartographer/commit/8366592cc429f1d6a593c795bc150823438c8598))
* **lint:** count the spellings of type in value_case_variant, keyed and contract-named spellings win ([5e47273](https://github.com/BeppeTemp/cartographer/commit/5e4727309818a6c4fdd528e5340b045df22ba86c)), refs [#2966](https://github.com/BeppeTemp/cartographer/issues/2966)
* **lint:** the doctor notes a Source that points into a person's mailbox or drive ([cca838a](https://github.com/BeppeTemp/cartographer/commit/cca838ae92d7e827f2df74ef84a7318cb8fedc94)), refs [#2974](https://github.com/BeppeTemp/cartographer/issues/2974)
* **lint:** value_case_variant also counts the spellings of type ([5e47273](https://github.com/BeppeTemp/cartographer/commit/5e4727309818a6c4fdd528e5340b045df22ba86c))
* **main:** a configured hook whose plugin lists other points stops the start ([1f326f2](https://github.com/BeppeTemp/cartographer/commit/1f326f29eb2cd57d703efd03b45cece3331e8f99))
* **main:** a model client can send extra headers and keeps them on its endpoint ([5fc6dc8](https://github.com/BeppeTemp/cartographer/commit/5fc6dc83e8deecc901fb02411a48c9b91c26d44c)), refs [#2968](https://github.com/BeppeTemp/cartographer/issues/2968) [#2377](https://github.com/BeppeTemp/cartographer/issues/2377)
* **main:** a model profile takes headers from environment variables ([99a2747](https://github.com/BeppeTemp/cartographer/commit/99a27476f400bb2863fc20f19b1e05e33435e77f)), refs [#2968](https://github.com/BeppeTemp/cartographer/issues/2968) [#2377](https://github.com/BeppeTemp/cartographer/issues/2377)
* **main:** a server side lists its hook points under components.server.hooks ([1f326f2](https://github.com/BeppeTemp/cartographer/commit/1f326f29eb2cd57d703efd03b45cece3331e8f99)), refs [#2972](https://github.com/BeppeTemp/cartographer/issues/2972)
* **main:** the plugin manifest lists the hook points it implements ([1f326f2](https://github.com/BeppeTemp/cartographer/commit/1f326f29eb2cd57d703efd03b45cece3331e8f99))
* **main:** the previews, validate, list and the update diff show the hook points ([1f326f2](https://github.com/BeppeTemp/cartographer/commit/1f326f29eb2cd57d703efd03b45cece3331e8f99))
* **main:** the server log says how long cloning, mounting and indexing took at start ([ad2000d](https://github.com/BeppeTemp/cartographer/commit/ad2000db9de30c63d3d85736da586249c6899a22))
* **mcp:** /api/v1 changes and events gain last_token and tokens ([b2e3ec7](https://github.com/BeppeTemp/cartographer/commit/b2e3ec746eb28c3632b7af4f12fa9e40e0e91e67))
* **mcp:** a call cancelled while it waits for a plugin slot says cancelled, not busy ([69e199b](https://github.com/BeppeTemp/cartographer/commit/69e199bc8b86531bf37a766281ea4d648a0a89c3))
* **mcp:** a caller scoped to maps, journals or types gets kb_status with access only ([5506864](https://github.com/BeppeTemp/cartographer/commit/5506864eafc808d79b5349334f13a1eba8610c39)), refs [#2971](https://github.com/BeppeTemp/cartographer/issues/2971)
* **mcp:** a KB is mounted and unmounted in a running server ([4694419](https://github.com/BeppeTemp/cartographer/commit/4694419e862423dc993ee378dd8fc0043ef08410))
* **mcp:** a KB mounted live is wired like one mounted at start ([593f8ef](https://github.com/BeppeTemp/cartographer/commit/593f8ef586b6eb4271100d44fc2f51e69b50e195))
* **mcp:** a Map takes a one-line description ([da3b7db](https://github.com/BeppeTemp/cartographer/commit/da3b7dbc86076ae1d77e684ae3b8595ddccc8144)), refs [#2964](https://github.com/BeppeTemp/cartographer/issues/2964)
* **mcp:** a server script can emit partial text to the page of its call ([af3678d](https://github.com/BeppeTemp/cartographer/commit/af3678d1e064ae1af826af922bf4dd5158c79515)), refs [#2949](https://github.com/BeppeTemp/cartographer/issues/2949)
* **mcp:** a server with one service account can commit every write as itself ([007f9c1](https://github.com/BeppeTemp/cartographer/commit/007f9c17b66e26617bb1ae1591dbb92f1abf72d5))
* **mcp:** a transferred page keeps its links, as cross-KB links in the source ([b5cd78f](https://github.com/BeppeTemp/cartographer/commit/b5cd78f29a1c7321a560a19a99a62c100a30fb55))
* **mcp:** atlas_overview, kb_guide and the Atlas overview show what a Map is for ([6d5642d](https://github.com/BeppeTemp/cartographer/commit/6d5642d2e597c5a975183676d6562f2b9758cbb9)), refs [#2964](https://github.com/BeppeTemp/cartographer/issues/2964)
* **mcp:** changes_since names the token behind each change, not only the commit's author ([b2e3ec7](https://github.com/BeppeTemp/cartographer/commit/b2e3ec746eb28c3632b7af4f12fa9e40e0e91e67))
* **mcp:** concept_transfer leaves cross-KB links, not plain text, in the source KB ([b5cd78f](https://github.com/BeppeTemp/cartographer/commit/b5cd78f29a1c7321a560a19a99a62c100a30fb55))
* **mcp:** graph_context and link_suggest report truncated and total when they cut ([43a53f8](https://github.com/BeppeTemp/cartographer/commit/43a53f8acc7cb1d447e969515ff1abc817205521))
* **mcp:** graph_edges returns the links among many pages and their degrees in one call ([6ddf9f0](https://github.com/BeppeTemp/cartographer/commit/6ddf9f028cee73f597c8712a1b74109dc5cbf46d))
* **mcp:** http.request can hand a response to a script one line at a time ([2f5b631](https://github.com/BeppeTemp/cartographer/commit/2f5b631f26c27fcec5b20acbc03ee600ba9254c3)), refs [#2949](https://github.com/BeppeTemp/cartographer/issues/2949)
* **mcp:** kb_status access reflects a read-only connection ([e8487ee](https://github.com/BeppeTemp/cartographer/commit/e8487eeb4cb6ae966f6c6b702eb780c494383537)), refs [#2971](https://github.com/BeppeTemp/cartographer/issues/2971)
* **mcp:** kb_status reports the registry entry of a KB, with its project link ([790cf64](https://github.com/BeppeTemp/cartographer/commit/790cf6497108265c4492e19fdcfb9137a5a77fee))
* **mcp:** kb_status says what the caller may do on the KB ([5506864](https://github.com/BeppeTemp/cartographer/commit/5506864eafc808d79b5349334f13a1eba8610c39))
* **mcp:** MCP clients behind single sign-on are told where to log in ([5c91555](https://github.com/BeppeTemp/cartographer/commit/5c9155587c5fdf6a644993628e8be88aaa71061e))
* **mcp:** search reports truncated and total_at_least when more matches exist than limit ([43a53f8](https://github.com/BeppeTemp/cartographer/commit/43a53f8acc7cb1d447e969515ff1abc817205521)), refs [#2969](https://github.com/BeppeTemp/cartographer/issues/2969)
* **mcp:** search, graph_context and link_suggest say when they cut their answer ([43a53f8](https://github.com/BeppeTemp/cartographer/commit/43a53f8acc7cb1d447e969515ff1abc817205521))
* **mcp:** the any-term fallback of search drops stopwords ([4f909fe](https://github.com/BeppeTemp/cartographer/commit/4f909fed54c8e5a43cb332a4b7d48c7d033c82b6))
* **mcp:** the plugin page relay answers as a stream when the Atlas asks for one ([2d46010](https://github.com/BeppeTemp/cartographer/commit/2d46010ab45e6a17794f63fcf71539d0234b96a4)), refs [#2949](https://github.com/BeppeTemp/cartographer/issues/2949)
* **mcp:** with git.identities_only on, the Cartographer-Author of a request no longer decides who a commit is by ([007f9c1](https://github.com/BeppeTemp/cartographer/commit/007f9c17b66e26617bb1ae1591dbb92f1abf72d5))
* the server asks the grants hook, caches the answer and falls back to the static policy ([573dad6](https://github.com/BeppeTemp/cartographer/commit/573dad6b672e421801c38a0ae1910ed2ba9e6d6c))
* the start log and doctor report the client tokens the default withheld secrets from ([f7e8a15](https://github.com/BeppeTemp/cartographer/commit/f7e8a154adea34c8560877c18dbaeb7525a10778))


### Bug Fixes

* a grants answer out of bounds counts as a failure of the hook ([a771292](https://github.com/BeppeTemp/cartographer/commit/a771292e00810be9681075c8c7ac9353215e3018))
* a plugin page gets its tool's result alone, a modified click opens a new tab, and the docs match the code ([a299d03](https://github.com/BeppeTemp/cartographer/commit/a299d035af3ab956da33075a3d483884e8f3b0d8))
* a Surveyor unit is done only when its source was read ([943599c](https://github.com/BeppeTemp/cartographer/commit/943599c4451b8fb51ccbe0d75a5e2e1d04885c52))
* a Surveyor unit that keeps failing is blocked ([943599c](https://github.com/BeppeTemp/cartographer/commit/943599c4451b8fb51ccbe0d75a5e2e1d04885c52)), refs [#2959](https://github.com/BeppeTemp/cartographer/issues/2959)
* **atlas:** a plugin's newer commit links to its page and the plugin panel has a margin ([29f8adf](https://github.com/BeppeTemp/cartographer/commit/29f8adfcb22a636a6fbd32b513821c9298248a37))
* **atlas:** a shell test in a code block is not a link ([6407f88](https://github.com/BeppeTemp/cartographer/commit/6407f886183f5c99c8a2a4d08ca4bb09f2472a54)), refs [#2954](https://github.com/BeppeTemp/cartographer/issues/2954)
* **atlas:** show the text in angle brackets instead of dropping it ([6407f88](https://github.com/BeppeTemp/cartographer/commit/6407f886183f5c99c8a2a4d08ca4bb09f2472a54))
* **cli:** adding a server never deletes another server's token file ([cae8d1c](https://github.com/BeppeTemp/cartographer/commit/cae8d1c894f7dafdd2b0d66408427802d715fa47))
* **client:** a binding that worked no longer waits for a skipping server, and a skipped KB is not reported as a server that has not answered ([402d899](https://github.com/BeppeTemp/cartographer/commit/402d8994307b2378aa67ca67521754025317b360))
* **client:** a client file that cannot be rewritten no longer stops the sync ([#3038](https://github.com/BeppeTemp/cartographer/issues/3038)) ([367a1d7](https://github.com/BeppeTemp/cartographer/commit/367a1d7183b46a92084c50e6341af64ecb553d79))
* **client:** a Codex config.toml update is one guarded read-merge-write that keeps what Codex saved meanwhile ([c85f04b](https://github.com/BeppeTemp/cartographer/commit/c85f04ba295e13e5f6c77896a5c12b59674e3b53))
* **client:** a Codex config.toml with an inline mcp_servers table is refused instead of made invalid, and text in multi-line strings is left alone ([af3bbed](https://github.com/BeppeTemp/cartographer/commit/af3bbedc3dbf4d51fcc4d5a8279b3c421451bd14)), refs [#1623](https://github.com/BeppeTemp/cartographer/issues/1623) [#61](https://github.com/BeppeTemp/cartographer/issues/61)
* **client:** a dry run that adds a server uses only the settings given for it ([203edd6](https://github.com/BeppeTemp/cartographer/commit/203edd6917e2af320c0eb5c78f923d60f8eb1dae))
* **client:** a failed model call writes its status or its class in the KB, and the provider's own text only in the Surveyor's log ([62a5f70](https://github.com/BeppeTemp/cartographer/commit/62a5f70c009d58a94d618434c6b3e6047be5fcec))
* **client:** a KB keeps its files, pins and options when another server changes its list ([30b5aac](https://github.com/BeppeTemp/cartographer/commit/30b5aaca4ef00993c372dc26332812ee10f4c0d7))
* **client:** a key below the block in Codex's config.toml is kept once, and the file stays valid ([ebfc8b1](https://github.com/BeppeTemp/cartographer/commit/ebfc8b1b1e524cf5ee08f1321fb99d6b15a72f8e)), refs [#3036](https://github.com/BeppeTemp/cartographer/issues/3036)
* **client:** a lockfile entry out of place is reported by sync ([#3037](https://github.com/BeppeTemp/cartographer/issues/3037)) ([367a1d7](https://github.com/BeppeTemp/cartographer/commit/367a1d7183b46a92084c50e6341af64ecb553d79)), refs [#3038](https://github.com/BeppeTemp/cartographer/issues/3038) [#3039](https://github.com/BeppeTemp/cartographer/issues/3039) [#3040](https://github.com/BeppeTemp/cartographer/issues/3040) [#3041](https://github.com/BeppeTemp/cartographer/issues/3041)
* **client:** a lockfile that cannot be read is answered with the way that works, by sync, reconnect and doctor ([a299d03](https://github.com/BeppeTemp/cartographer/commit/a299d035af3ab956da33075a3d483884e8f3b0d8))
* **client:** a plugin's path is compared the way the file system reads it ([936a1c8](https://github.com/BeppeTemp/cartographer/commit/936a1c83b3498672fa6aeb86cc3126625edfc1a8))
* **client:** a poll waits as long as its recipe's timeout allows ([81fb0f4](https://github.com/BeppeTemp/cartographer/commit/81fb0f45287ba05e7869fdf131a02a4021b0b0c3))
* **client:** a refusal names its real cause, and so do the log of a skipped KB and an interrupted rebase ([b78b2dc](https://github.com/BeppeTemp/cartographer/commit/b78b2dc5f7b3e54ef67aa5da5ca15baa049c8532)), refs [#3048](https://github.com/BeppeTemp/cartographer/issues/3048) [#3049](https://github.com/BeppeTemp/cartographer/issues/3049) [#3050](https://github.com/BeppeTemp/cartographer/issues/3050)
* **client:** a rewritten client file is not rewritten again, the literal-token warning names it once, and the approval line says what --pending leaves out ([a299d03](https://github.com/BeppeTemp/cartographer/commit/a299d035af3ab956da33075a3d483884e8f3b0d8))
* **client:** a server renamed only in case keeps its token file ([203edd6](https://github.com/BeppeTemp/cartographer/commit/203edd6917e2af320c0eb5c78f923d60f8eb1dae))
* **client:** a server that left the list keeps its own token variable, and a call that names it is refused ([8188340](https://github.com/BeppeTemp/cartographer/commit/81883403c1b24a51851a3f4ffc9ca44a23ad076a))
* **client:** a signature pin on an unsigned KB names --unpin-key, the pending notice names --yes, and the bind commands name each KB once ([0fbc12d](https://github.com/BeppeTemp/cartographer/commit/0fbc12d681e2f07665abb40947f76d35844bdc12))
* **client:** a skill that runs commands or an agent that acts without asking waits for an approval ([342f1a2](https://github.com/BeppeTemp/cartographer/commit/342f1a2b3f5ed196d12bfea966181f767ec9e2b2))
* **client:** a version of five or more groups stays in a report ([#3040](https://github.com/BeppeTemp/cartographer/issues/3040)) ([367a1d7](https://github.com/BeppeTemp/cartographer/commit/367a1d7183b46a92084c50e6341af64ecb553d79))
* **client:** an approval belongs to the server of its KB ([3da8f00](https://github.com/BeppeTemp/cartographer/commit/3da8f007fefef8f8728c7931b34218c2d6b5bc1c))
* **client:** connect, sync and disconnect keep the Codex tables and text they did not write ([cae8d1c](https://github.com/BeppeTemp/cartographer/commit/cae8d1c894f7dafdd2b0d66408427802d715fa47))
* **client:** hook and MCP registrations in client JSON files refuse to overwrite a concurrent save ([c85f04b](https://github.com/BeppeTemp/cartographer/commit/c85f04ba295e13e5f6c77896a5c12b59674e3b53))
* **client:** name a KB no agent receives and the command that binds it ([77f8bd7](https://github.com/BeppeTemp/cartographer/commit/77f8bd7b683cf5e910dbbcdb3ae1063f6c61a8f4)), refs [#2953](https://github.com/BeppeTemp/cartographer/issues/2953)
* **client:** no replacement line for a refused artifact ([#3039](https://github.com/BeppeTemp/cartographer/issues/3039)) ([367a1d7](https://github.com/BeppeTemp/cartographer/commit/367a1d7183b46a92084c50e6341af64ecb553d79))
* **client:** one server of the list cannot touch what another serves ([c71888d](https://github.com/BeppeTemp/cartographer/commit/c71888ded437fe5c9f9ca044b10e572fb3c110cf))
* **client:** redact bare IPv6 addresses in the feedback draft ([#2951](https://github.com/BeppeTemp/cartographer/issues/2951)) ([8156109](https://github.com/BeppeTemp/cartographer/commit/815610934fe051fd1cd237932c8c4b3c6b6f979d)), refs [#2950](https://github.com/BeppeTemp/cartographer/issues/2950)
* **client:** sync and connect say apart a file changed meanwhile, a symlink and an invalid artifact ([6fbb1f1](https://github.com/BeppeTemp/cartographer/commit/6fbb1f1bb1f0f83c7324f9bc1c7885c6cadaf0a2))
* **client:** sync keeps the tool limits, approvals and other keys a person set on the cartographer entry ([af3bbed](https://github.com/BeppeTemp/cartographer/commit/af3bbedc3dbf4d51fcc4d5a8279b3c421451bd14))
* **client:** sync merges into the client's config files and never overwrites a save the client made meanwhile ([c85f04b](https://github.com/BeppeTemp/cartographer/commit/c85f04ba295e13e5f6c77896a5c12b59674e3b53))
* **client:** sync removes only what it installed and keeps a copy of a changed file ([f65a616](https://github.com/BeppeTemp/cartographer/commit/f65a616983bcdfc5f5ec6ff201504cb1afbee428))
* **client:** sync says only what it did, and goes on when the client file cannot be rewritten ([367a1d7](https://github.com/BeppeTemp/cartographer/commit/367a1d7183b46a92084c50e6341af64ecb553d79))
* **client:** text of a KB's paths.yaml is printed on one line, escaped, everywhere ([71ad840](https://github.com/BeppeTemp/cartographer/commit/71ad840b33584789cb99e22ae0e44f20c5c60d73))
* **client:** the client remembers which server handed down each ancestor KB ([402d899](https://github.com/BeppeTemp/cartographer/commit/402d8994307b2378aa67ca67521754025317b360))
* **client:** the feedback redactor replaces an IPv4 address attached to a name ([6807759](https://github.com/BeppeTemp/cartographer/commit/68077596118312644b514eb53220e75deb263d9f)), refs [#2976](https://github.com/BeppeTemp/cartographer/issues/2976)
* **client:** the macOS tray no longer leaves a box with the server's name around the screen ([df4a61b](https://github.com/BeppeTemp/cartographer/commit/df4a61be5d4566f428788f6fb66ec8b7500f391d))
* **client:** the notice of a newer plugin ends when the plugin is updated ([54602da](https://github.com/BeppeTemp/cartographer/commit/54602da2609ae075b64f2df95c2ef7f61cd72a55)), refs [#3013](https://github.com/BeppeTemp/cartographer/issues/3013) [#3013](https://github.com/BeppeTemp/cartographer/issues/3013)
* **client:** the second sync leaves the hook entries as they are ([#3041](https://github.com/BeppeTemp/cartographer/issues/3041)) ([367a1d7](https://github.com/BeppeTemp/cartographer/commit/367a1d7183b46a92084c50e6341af64ecb553d79))
* **client:** the single-server form warning names the file once, and is not printed when the file cannot be rewritten ([a299d03](https://github.com/BeppeTemp/cartographer/commit/a299d035af3ab956da33075a3d483884e8f3b0d8))
* **client:** the stdio bridges answer every request when the server's 200 is not a JSON-RPC response ([807456f](https://github.com/BeppeTemp/cartographer/commit/807456f4062e55812dd3cd4a586587aebc6e58c2)), refs [#2958](https://github.com/BeppeTemp/cartographer/issues/2958)
* **client:** what an approved artifact runs reaches the server of its KB ([c66ffb6](https://github.com/BeppeTemp/cartographer/commit/c66ffb6e3969ab73821809313adb8f5291ec6409))
* **client:** with one server listed, a call that names `<server>/<kb>` of a server that is not in the client file is refused and nothing is sent ([8188340](https://github.com/BeppeTemp/cartographer/commit/81883403c1b24a51851a3f4ffc9ca44a23ad076a))
* **docs:** the upgrade notes and the client pages say what 0.34 does ([a63fa68](https://github.com/BeppeTemp/cartographer/commit/a63fa687f7bc3e031985c430e94bc85ebfa06e94))
* **git:** a temporary folder that is missing is reported, with TMPDIR and its path in the log, instead of a missing git identity ([0fbc12d](https://github.com/BeppeTemp/cartographer/commit/0fbc12d681e2f07665abb40947f76d35844bdc12)), refs [#3042](https://github.com/BeppeTemp/cartographer/issues/3042) [#3043](https://github.com/BeppeTemp/cartographer/issues/3043) [#3044](https://github.com/BeppeTemp/cartographer/issues/3044) [#3045](https://github.com/BeppeTemp/cartographer/issues/3045) [#3047](https://github.com/BeppeTemp/cartographer/issues/3047)
* **kb:** a conflict resolved with edit keeps the page's status, not the server's degraded marker ([a5f9a85](https://github.com/BeppeTemp/cartographer/commit/a5f9a85919495fc44dbe3d70a8cd163dde2904f8)), refs [#2957](https://github.com/BeppeTemp/cartographer/issues/2957)
* **kb:** a control character in paths.yaml is reported, and its text served on one line ([69a6d38](https://github.com/BeppeTemp/cartographer/commit/69a6d38ef64d27ec6937075199056c8126b36163))
* **kb:** a frontmatter value that looks like YAML syntax, a number or a boolean is written in quotes ([b1628d9](https://github.com/BeppeTemp/cartographer/commit/b1628d9323ab7203c6dbb04f1282b52272ede642))
* **kb:** a git remote that never answers no longer keeps the other KBs from being served ([582a4d2](https://github.com/BeppeTemp/cartographer/commit/582a4d20d48a24e3b923eae4acccbefb46b10065))
* **kb:** a git that failed to start is no longer remembered as a detached HEAD ([05edc79](https://github.com/BeppeTemp/cartographer/commit/05edc79b186377057d4d8f5f351e159ea0fc7123))
* **kb:** a KB left out for its settings or its name is listed as skipped, and a changed kbs[].remote is said ([582a4d2](https://github.com/BeppeTemp/cartographer/commit/582a4d20d48a24e3b923eae4acccbefb46b10065)), refs [#2956](https://github.com/BeppeTemp/cartographer/issues/2956)
* **kb:** a KB that is not mounted says why and what settles it ([549a568](https://github.com/BeppeTemp/cartographer/commit/549a568a0ba28057b0de2a95ffacc97104512c3f))
* **kb:** a KB with no name whose remote ends in a query or a fragment is named without it, so it is cloned again under the new name and its old folder stays ([d9de8ad](https://github.com/BeppeTemp/cartographer/commit/d9de8adb5eed6ab1afe52c4d039ac787a27d192a))
* **kb:** a KB's settings.yaml that only lacks the schema's comments is not rewritten, committed or pushed ([4660776](https://github.com/BeppeTemp/cartographer/commit/4660776d1166504c207b6acf351f2ac817c2cb2c))
* **kb:** a published branch deleted on the remote is not created again, and kb reauthor refuses a rewritten remote ([af2e133](https://github.com/BeppeTemp/cartographer/commit/af2e1331d31335b228d8db68c697c8ad52eb5965))
* **kb:** a push is refused when the remote's branch is no longer where the server saw it ([af2e133](https://github.com/BeppeTemp/cartographer/commit/af2e1331d31335b228d8db68c697c8ad52eb5965))
* **kb:** a rebase the server started is always undone, and kb_status says when one is open ([d9047bd](https://github.com/BeppeTemp/cartographer/commit/d9047bd211beb9c884a2e5b8b5588646254a98a7))
* **kb:** a remote whose password has no clear end is not shown ([dbaf191](https://github.com/BeppeTemp/cartographer/commit/dbaf19162c201a8e31d6bc02d92042a68cc68df3))
* **kb:** a rewritten remote is followed when nothing waits, and stops the KB when something does ([af2e133](https://github.com/BeppeTemp/cartographer/commit/af2e1331d31335b228d8db68c697c8ad52eb5965))
* **kb:** a Surveyor launched with --once delivers its last runs before it closes ([7cbf035](https://github.com/BeppeTemp/cartographer/commit/7cbf0357c3a782db1df51f522c3344f0ddfaeb8c))
* **kb:** commits left behind by an outage or a stop are pushed without waiting for the next write ([289c20d](https://github.com/BeppeTemp/cartographer/commit/289c20d971db451cae047bae2e314080b1df5ed8))
* **kb:** commits removed from a KB's remote are not sent back by the server ([af2e133](https://github.com/BeppeTemp/cartographer/commit/af2e1331d31335b228d8db68c697c8ad52eb5965))
* **kb:** git maintenance no longer runs beside the server's own git ([95a6af2](https://github.com/BeppeTemp/cartographer/commit/95a6af271a58a49bd4b60ae313bef3f3d8b62b80))
* **kb:** kb_status and sync_status report failed, with the way out, while a rebase state is in the clone ([d9047bd](https://github.com/BeppeTemp/cartographer/commit/d9047bd211beb9c884a2e5b8b5588646254a98a7)), refs [#201](https://github.com/BeppeTemp/cartographer/issues/201)
* **kb:** KBs scaffolded at the same time keep their own author and settings ([975fb77](https://github.com/BeppeTemp/cartographer/commit/975fb77e6480cb92d8cd0e670d0a22bf204bca91))
* **kb:** refuse a write to a git-ignored path instead of losing it ([799ec6c](https://github.com/BeppeTemp/cartographer/commit/799ec6c251c8f78525337025ed12c4d87572e3d2)), refs [#2952](https://github.com/BeppeTemp/cartographer/issues/2952)
* **kb:** settings.yaml applies also when a push retry or a conflict merge pulled it ([7b11602](https://github.com/BeppeTemp/cartographer/commit/7b1160253d9352e43839ee52cd561cda46b55fe0))
* **kb:** the server does not start when kbs[].name holds one of / \ : @ ? # and names the entry by its index; a URL belongs in remote ([d9de8ad](https://github.com/BeppeTemp/cartographer/commit/d9de8adb5eed6ab1afe52c4d039ac787a27d192a))
* **kb:** the server no longer undoes an operator's rebase, and undoes its own in a KB inside a larger repository ([0cc548d](https://github.com/BeppeTemp/cartographer/commit/0cc548ddcd92d20139acbf0ce387f4d8b22b93ec))
* **kb:** what git says about a remote is cleaned in one pass over all the remotes, and a KB is named after the cleaned address ([d9de8ad](https://github.com/BeppeTemp/cartographer/commit/d9de8adb5eed6ab1afe52c4d039ac787a27d192a))
* **lint:** a broken link to a folder is named as written, without `.md` ([a299d03](https://github.com/BeppeTemp/cartographer/commit/a299d035af3ab956da33075a3d483884e8f3b0d8)), refs [#3059](https://github.com/BeppeTemp/cartographer/issues/3059) [#3060](https://github.com/BeppeTemp/cartographer/issues/3060) [#3061](https://github.com/BeppeTemp/cartographer/issues/3061) [#3062](https://github.com/BeppeTemp/cartographer/issues/3062) [#3063](https://github.com/BeppeTemp/cartographer/issues/3063) [#3064](https://github.com/BeppeTemp/cartographer/issues/3064) [#3065](https://github.com/BeppeTemp/cartographer/issues/3065)
* **mcp:** a refused token gets the documented error body under /api/ ([da9a971](https://github.com/BeppeTemp/cartographer/commit/da9a9714c6a6e6c2fcbeb89565e9deb10607974d))
* **mcp:** a write's answer no longer passes an earlier push failure off as its own ([289c20d](https://github.com/BeppeTemp/cartographer/commit/289c20d971db451cae047bae2e314080b1df5ed8)), refs [#2955](https://github.com/BeppeTemp/cartographer/issues/2955)
* **mcp:** an unmount waits for background syncs, loses no push and stays true to the other KBs ([94337a2](https://github.com/BeppeTemp/cartographer/commit/94337a2eee0e2f204f6a202dab5e9b5c1aa21d72))
* **mcp:** git_conflict_resolve follows artifacts: r on a file outside the pages ([a6ee0bd](https://github.com/BeppeTemp/cartographer/commit/a6ee0bd131716fd4b37c563a77bb11906daaa959))
* **mcp:** index_get, concept_batch expand and secret_set refusals say what to do ([0fbc12d](https://github.com/BeppeTemp/cartographer/commit/0fbc12d681e2f07665abb40947f76d35844bdc12))
* **mcp:** the guide says how a gap is settled and how a registry entry is written, and seven messages say what to do ([0fbc12d](https://github.com/BeppeTemp/cartographer/commit/0fbc12d681e2f07665abb40947f76d35844bdc12))
* **sync:** an empty CLAUDE.md, AGENTS.md, config.toml or hooks.json you had stays after a disconnect ([cae8d1c](https://github.com/BeppeTemp/cartographer/commit/cae8d1c894f7dafdd2b0d66408427802d715fa47))
* **sync:** workspace unbind keeps an edited skill, agent or hook left in an older folder ([cae8d1c](https://github.com/BeppeTemp/cartographer/commit/cae8d1c894f7dafdd2b0d66408427802d715fa47))
* the refusal of a second grants or identity hook names the hooks ([a771292](https://github.com/BeppeTemp/cartographer/commit/a771292e00810be9681075c8c7ac9353215e3018)), refs [#3053](https://github.com/BeppeTemp/cartographer/issues/3053)
* the Surveyor ingests a document that goes back to an earlier version, and never an older one after a newer ([943599c](https://github.com/BeppeTemp/cartographer/commit/943599c4451b8fb51ccbe0d75a5e2e1d04885c52))
* the Surveyor synthesis writes its gaps with a token that is not an admin one ([553eb43](https://github.com/BeppeTemp/cartographer/commit/553eb430973372e962723e17872c9330d9f24b29)), refs [#3046](https://github.com/BeppeTemp/cartographer/issues/3046) [#3043](https://github.com/BeppeTemp/cartographer/issues/3043)


### Performance Improvements

* **kb:** a server with many KBs asks git again only when a clone changed ([05edc79](https://github.com/BeppeTemp/cartographer/commit/05edc79b186377057d4d8f5f351e159ea0fc7123))
* **lint:** a write no longer reads the whole KB to find who cites a page ([f71a00c](https://github.com/BeppeTemp/cartographer/commit/f71a00c41fea3144e9de36664f28587f5239db31))
* **lint:** the secret scan skips a line that holds no token prefix ([f71a00c](https://github.com/BeppeTemp/cartographer/commit/f71a00c41fea3144e9de36664f28587f5239db31)), refs [#2960](https://github.com/BeppeTemp/cartographer/issues/2960)
* **main:** clone the missing KBs four at a time at start ([ad2000d](https://github.com/BeppeTemp/cartographer/commit/ad2000db9de30c63d3d85736da586249c6899a22))
* **main:** the missing KBs are cloned in parallel, four at a time, and applied in the order of kbs[] ([ad2000d](https://github.com/BeppeTemp/cartographer/commit/ad2000db9de30c63d3d85736da586249c6899a22)), refs [#2963](https://github.com/BeppeTemp/cartographer/issues/2963)
* **mcp:** at most four background syncs run at a time, whatever the number of KBs ([05edc79](https://github.com/BeppeTemp/cartographer/commit/05edc79b186377057d4d8f5f351e159ea0fc7123))
* **mcp:** the check of the push state starts no git for a KB where nothing changed ([05edc79](https://github.com/BeppeTemp/cartographer/commit/05edc79b186377057d4d8f5f351e159ea0fc7123))

## [0.33.1](https://github.com/BeppeTemp/cartographer/compare/v0.33.0...v0.33.1) (2026-12-23)


### MCP tools

#### Features

* a server script keeps ephemeral state in the state module, per plugin and KB ([#2893](https://github.com/BeppeTemp/cartographer/issues/2893)) ([3857ffb](https://github.com/BeppeTemp/cartographer/commit/3857ffb56acfda2240fb2ebbe9766b0f0e4267d4))
* a server script reads who called it with kb.caller() ([#2892](https://github.com/BeppeTemp/cartographer/issues/2892)) ([03bb831](https://github.com/BeppeTemp/cartographer/commit/03bb831aef6a19e9c6aa8a07c0e1147782446b00))
* lease, named expiring claims for writers sharing work, a lost race being a result ([#2891](https://github.com/BeppeTemp/cartographer/issues/2891)) ([6b2719b](https://github.com/BeppeTemp/cartographer/commit/6b2719b0d8ed1796ac2fd089fe96d4b3098c4a36))
* one script slot per plugin, at most four at once, instead of one per process ([#2889](https://github.com/BeppeTemp/cartographer/issues/2889)) ([6cff4c6](https://github.com/BeppeTemp/cartographer/commit/6cff4c6721afcd1f8bbdbad9aeaeda8cdd25b219))

#### Bug Fixes

* a conflict side that moved is not a deleted page ([5811636](https://github.com/BeppeTemp/cartographer/commit/5811636a7c77c7570afb54027b9cdd33d4e4d450))
* a script's kb.call no longer gets the doctor nudge appended to its JSON ([#2890](https://github.com/BeppeTemp/cartographer/issues/2890)) ([c65f50c](https://github.com/BeppeTemp/cartographer/commit/c65f50c2103bd7a614b48e9b00c0b275065f58ab))
* concurrent state sets cannot pass the process cap ([#2933](https://github.com/BeppeTemp/cartographer/issues/2933)) ([11777f1](https://github.com/BeppeTemp/cartographer/commit/11777f1564efda81c14b4705645d6b7fe8f7ff45))
* correct three answers that sent the caller the wrong way ([e5ebb9a](https://github.com/BeppeTemp/cartographer/commit/e5ebb9a0dcc13d8c08455554552f7244d1443788)), refs [#2936](https://github.com/BeppeTemp/cartographer/issues/2936)
* deny a routed call before naming its unknown argument ([ad99119](https://github.com/BeppeTemp/cartographer/commit/ad99119ec56b77f9c8d6829f767aec93ae70e0a3)), refs [#2945](https://github.com/BeppeTemp/cartographer/issues/2945)
* gate_check judges a map index by the index rules ([88b8d59](https://github.com/BeppeTemp/cartographer/commit/88b8d5987f983243a60b3b4ddd63e228a5d4f190)), refs [#2898](https://github.com/BeppeTemp/cartographer/issues/2898)
* git_conflict_resolve merges the remote's current commit and says when the push failed ([17ade0e](https://github.com/BeppeTemp/cartographer/commit/17ade0e1c6fa6b3e61d57773632eaf95a99a6b14)), refs [#2910](https://github.com/BeppeTemp/cartographer/issues/2910)
* give every event stream reader a cursor to resume from ([0d1dfde](https://github.com/BeppeTemp/cartographer/commit/0d1dfdeb6d3529e6fdbaf48d86010fc208bd05b2)), refs [#2922](https://github.com/BeppeTemp/cartographer/issues/2922) [#2888](https://github.com/BeppeTemp/cartographer/issues/2888)
* name a wrong argument to a map-scoped token too ([4393c1f](https://github.com/BeppeTemp/cartographer/commit/4393c1f3a03814ff46973b64c994a551ca28a3a8)), refs [#2943](https://github.com/BeppeTemp/cartographer/issues/2943)
* name the hand edit that stops a conflict resolution ([e06369a](https://github.com/BeppeTemp/cartographer/commit/e06369a596080e675894fd85b5e9885101ff34d4)), refs [#2935](https://github.com/BeppeTemp/cartographer/issues/2935)
* name the wrong argument instead of refusing it as out of scope ([11364b6](https://github.com/BeppeTemp/cartographer/commit/11364b60b122fcace03b1e0a813177762fde8613)), refs [#2921](https://github.com/BeppeTemp/cartographer/issues/2921)
* read the sides of an open conflict with concept_read rev ([e4a505f](https://github.com/BeppeTemp/cartographer/commit/e4a505f28d453ca3c6d470d3820bb0e2a59fa550)), refs [#2909](https://github.com/BeppeTemp/cartographer/issues/2909)
* refuse a misspelled edit key and name the way out of six refusals ([c84f351](https://github.com/BeppeTemp/cartographer/commit/c84f351f8d05a6d84301e9858dccd6b413d10188)), refs [#2926](https://github.com/BeppeTemp/cartographer/issues/2926) [#1105](https://github.com/BeppeTemp/cartographer/issues/1105)
* refuse a tool call whose arguments repeat a key ([b1d79bd](https://github.com/BeppeTemp/cartographer/commit/b1d79bdf72f5cab800af2906083847b258c0aa1d))
* refuse fields a batch operation does not take ([e6ebc19](https://github.com/BeppeTemp/cartographer/commit/e6ebc19f06aa550e233e42c11c425afb871b18f1)), refs [#2906](https://github.com/BeppeTemp/cartographer/issues/2906) [#114](https://github.com/BeppeTemp/cartographer/issues/114)
* say why a lease renewal lost and describe hidden tools ([d350a34](https://github.com/BeppeTemp/cartographer/commit/d350a34d8c5ba731470ab2e0073549b97dee2c55)), refs [#2923](https://github.com/BeppeTemp/cartographer/issues/2923) [#2891](https://github.com/BeppeTemp/cartographer/issues/2891) [#2892](https://github.com/BeppeTemp/cartographer/issues/2892) [#2893](https://github.com/BeppeTemp/cartographer/issues/2893)
* the conflict skill reads both sides of a page ([5811636](https://github.com/BeppeTemp/cartographer/commit/5811636a7c77c7570afb54027b9cdd33d4e4d450)), refs [#2916](https://github.com/BeppeTemp/cartographer/issues/2916)
* the range of an event starts at its first listed commit ([80aa7a2](https://github.com/BeppeTemp/cartographer/commit/80aa7a2acd8720f1503d3b977d47600a9e1b3b9b))


### Lint & repair

#### Bug Fixes

* do not report a labelled wiki-link line as a repeated_fact ([0270d2b](https://github.com/BeppeTemp/cartographer/commit/0270d2b9ba1835f506491a50c3059e0507d59062)), refs [#2895](https://github.com/BeppeTemp/cartographer/issues/2895)
* personal_data no longer reports a systemd unit name as an email address ([#2901](https://github.com/BeppeTemp/cartographer/issues/2901)) ([726e365](https://github.com/BeppeTemp/cartographer/commit/726e36504bfae79efad2a8d18caf510e756a3757))


### Client & CLI

#### Features

* cartographer watch follows a KB live, one line per changed concept ([#2888](https://github.com/BeppeTemp/cartographer/issues/2888)) ([c2f88f5](https://github.com/BeppeTemp/cartographer/commit/c2f88f5f2ec3806c551f4798091630b1b7026cfe))

#### Bug Fixes

* feedback keeps a systemd unit name instead of redacting it as an address ([b3b46fe](https://github.com/BeppeTemp/cartographer/commit/b3b46fe63f581685a36aacb9ead43207c9ad8bf4)), refs [#2908](https://github.com/BeppeTemp/cartographer/issues/2908)
* leave one entry per hook after a sync, for the KB's hooks too ([bb209e0](https://github.com/BeppeTemp/cartographer/commit/bb209e03a69b6cc95991ad9a3a7ccf4e7455a6af)), refs [#2919](https://github.com/BeppeTemp/cartographer/issues/2919)
* remove the hook entries an earlier version left behind ([0fa2bf7](https://github.com/BeppeTemp/cartographer/commit/0fa2bf7f558701a10d1365052facee16b10a234b)), refs [#2938](https://github.com/BeppeTemp/cartographer/issues/2938)
* replace our own hook when the home holds a space or a quote ([b6562a3](https://github.com/BeppeTemp/cartographer/commit/b6562a3276727be53539e3bb310701364fe4390e)), refs [#2905](https://github.com/BeppeTemp/cartographer/issues/2905)
* upgrade-repair retries a transient launchd bootstrap and starts a service its failed switch left stopped ([3166510](https://github.com/BeppeTemp/cartographer/commit/31665108a754acb4e1a99d2931ed35d44d16f2fe)), refs [#2885](https://github.com/BeppeTemp/cartographer/issues/2885)


### Server & KB

#### Bug Fixes

* a conflict registry entry names a file of the KB ([c1d856d](https://github.com/BeppeTemp/cartographer/commit/c1d856dda7c483752b25e1fde7054295f84c51f2))
* check a Map named to gate_check and drop a resolved conflict's error ([3791d3f](https://github.com/BeppeTemp/cartographer/commit/3791d3fd32abbbdb2043bfc3e2446cd963c78959)), refs [#2929](https://github.com/BeppeTemp/cartographer/issues/2929) [#2930](https://github.com/BeppeTemp/cartographer/issues/2930)
* drop a conflict once a later sync has settled it ([17ade0e](https://github.com/BeppeTemp/cartographer/commit/17ade0e1c6fa6b3e61d57773632eaf95a99a6b14))
* drop a recorded conflict resolution when the remote page changed ([15b3695](https://github.com/BeppeTemp/cartographer/commit/15b3695a833d0de11c2259af3ae6ea402844c68e)), refs [#2907](https://github.com/BeppeTemp/cartographer/issues/2907)
* keep one line per page when a curated index is reconciled ([7b82423](https://github.com/BeppeTemp/cartographer/commit/7b82423c70568ba2158f190b89377660e03b48a8)), refs [#2939](https://github.com/BeppeTemp/cartographer/issues/2939)
* keep open conflicts on the current remote side and commit the log line ([4de7f49](https://github.com/BeppeTemp/cartographer/commit/4de7f4988378e1c6301e52995c70b2831ac16595)), refs [#2920](https://github.com/BeppeTemp/cartographer/issues/2920)
* keep what either side and the operator wrote across a resolution ([e0dcada](https://github.com/BeppeTemp/cartographer/commit/e0dcada6019688913c302437e83a15e84ae4bad6)), refs [#2920](https://github.com/BeppeTemp/cartographer/issues/2920)
* name one way out in the flat-parent refusal ([645c194](https://github.com/BeppeTemp/cartographer/commit/645c19494ef6a71b058588398b4ecbd194ff017c)), refs [#2913](https://github.com/BeppeTemp/cartographer/issues/2913)
* refuse a page below a flat one and let kb_repair finish the expansion ([0cfb7b1](https://github.com/BeppeTemp/cartographer/commit/0cfb7b1909b7cdcc968104324f4797a6f4859b25)), refs [#2897](https://github.com/BeppeTemp/cartographer/issues/2897)
* register every conflicting file at once and unlist a deleted page ([c5658b6](https://github.com/BeppeTemp/cartographer/commit/c5658b69629c9e0934bfa6e1f71b2f52b0131ec9)), refs [#2924](https://github.com/BeppeTemp/cartographer/issues/2924) [#2925](https://github.com/BeppeTemp/cartographer/issues/2925)
* resolve a conflict with the side that deleted the file ([ea8992f](https://github.com/BeppeTemp/cartographer/commit/ea8992f820cc8765659def6d621cf57a4be7f2cc)), refs [#2900](https://github.com/BeppeTemp/cartographer/issues/2900)
* the flat-parent refusal names the batch's expand for a parent the batch creates ([5a7f79f](https://github.com/BeppeTemp/cartographer/commit/5a7f79fc30c97be5c27db8dcd8c7c844d511434c))


### General

#### Bug Fixes

* **docs:** a direct URL sees a plugin's server-side tools ([4ac65fe](https://github.com/BeppeTemp/cartographer/commit/4ac65fe59806bdf0f0c6cdeaefaefadc60d48a43)), refs [#2894](https://github.com/BeppeTemp/cartographer/issues/2894)
* **docs:** name the ways out that work for a flat page and a stopped service ([5a7f79f](https://github.com/BeppeTemp/cartographer/commit/5a7f79fc30c97be5c27db8dcd8c7c844d511434c))
* **docs:** tell the conflict skill what can be read and merged ([118ef7c](https://github.com/BeppeTemp/cartographer/commit/118ef7c96a3f12baaf5bfaa3004fb013a1d32c3a))

## [0.33.0](https://github.com/BeppeTemp/cartographer/compare/v0.32.0...v0.33.0) (2026-12-18)


### Atlas

#### Features

* a plugin's own page in the Atlas, served sandboxed on an opaque origin ([#2789](https://github.com/BeppeTemp/cartographer/issues/2789)) ([e048f2f](https://github.com/BeppeTemp/cartographer/commit/e048f2f8a702fac8f3b22d193f3149e3fcc35a1e))
* a plugin's page calls its own plugin's read-only tools ([9430194](https://github.com/BeppeTemp/cartographer/commit/9430194b54829fb14b77de192bd9de09188d01ea)), closes [#2788](https://github.com/BeppeTemp/cartographer/issues/2788)


### MCP tools

#### Features

* /health auth_reload for an admin caller while a token file or a hook credential is bad ([d4cee14](https://github.com/BeppeTemp/cartographer/commit/d4cee1420bfeef8e7347858c207e5f6cb457e60e))
* a bounded regular-file read shared by token files and, next, hook credentials ([1e374ef](https://github.com/BeppeTemp/cartographer/commit/1e374ef5babc5f656b3664149bc0a86e5f188ce5))
* a drafts-only token creates, edits and deletes draft pages only ([92928b2](https://github.com/BeppeTemp/cartographer/commit/92928b2a0acbcc92f73669e21b3c47ab48d8389e))
* a drafts-only token moves drafts and is closed out of every other write tool ([fc44b17](https://github.com/BeppeTemp/cartographer/commit/fc44b175ba42cfea583ced4e44f1576c6efe86e9))
* a file-backed store of pending import sessions ([3b5838f](https://github.com/BeppeTemp/cartographer/commit/3b5838fd70d544c9cca609f480b70e5b8a5e2be8))
* a limiter of distinct refused bearers per peer ([ab5e564](https://github.com/BeppeTemp/cartographer/commit/ab5e564fd8cd13e6a49752acb5cbc54c6465c1c8))
* a plugin's server tool registered atlas=True is callable through a UI API relay route ([9f195b0](https://github.com/BeppeTemp/cartographer/commit/9f195b0eb6cc3c4f8cac75620f75e62822f5c9d5)), closes [#2788](https://github.com/BeppeTemp/cartographer/issues/2788)
* a reload applies a changed auth.rate_limit and counts it as an auth change ([f017d16](https://github.com/BeppeTemp/cartographer/commit/f017d16a5077996aa86b4ac04a458ad00f8ba7ff))
* a session lists the KBs it only reaches read-only on one line of the guide ([55a19fe](https://github.com/BeppeTemp/cartographer/commit/55a19fefcea4b63917e82938b2f772210f8c04a7))
* a shared sentence names the KBs a session only reaches read-only ([96a57f1](https://github.com/BeppeTemp/cartographer/commit/96a57f1f1a466c66302cea907faa6efcec8c3134))
* accept secrets: allow on a role rule ([f557a93](https://github.com/BeppeTemp/cartographer/commit/f557a93bba8de153237e9a85b415a9f3254a9ef9))
* admin-only route for the last use of each token ([de36643](https://github.com/BeppeTemp/cartographer/commit/de3664325f04d3418aac2af526823b5680c6a905))
* an isolated routed session is confirmed by the server and hides every KB outside its set from one predicate ([c68c06f](https://github.com/BeppeTemp/cartographer/commit/c68c06fcf59dabaf71931815bc0552b4447d5208))
* an isolated session's guide, relations, search and link states name no KB outside its set ([41bf094](https://github.com/BeppeTemp/cartographer/commit/41bf0947f5fc2cbe86ce9238c07bdbac442035e3))
* artifact_write and the target side of artifact_move refuse a new or changed shell descriptor; identical bytes and kb_repair pass ([ba5ec86](https://github.com/BeppeTemp/cartographer/commit/ba5ec866637d4bd6d1f3cb39a66de3c83b251241))
* artifact_write and the target side of artifact_move refuse a new or changed SKILL.md or agent file that declares such a server; identical bytes and kb_repair pass ([b0f7b7e](https://github.com/BeppeTemp/cartographer/commit/b0f7b7eb8d8f9328ef9b8c7f58ca023f7fb7dff9))
* asset_write and concept_transfer refuse a file whose bytes do not match its extension ([af19d82](https://github.com/BeppeTemp/cartographer/commit/af19d8239d143572981c81f1de82c59abdc2fd7a))
* audit each lockout and name the 429 to the client ([ccfe63a](https://github.com/BeppeTemp/cartographer/commit/ccfe63af5ab000021acc08d3227c5c10db618747))
* audit.ToolAuthLockout and mcpserver.AuditAuthLockout, wired to the token store's OnLockout in serveHTTP ([ccfe63a](https://github.com/BeppeTemp/cartographer/commit/ccfe63af5ab000021acc08d3227c5c10db618747))
* auth.rate_limit configuration key and shared addresses ([f017d16](https://github.com/BeppeTemp/cartographer/commit/f017d16a5077996aa86b4ac04a458ad00f8ba7ff))
* brake failed authentications with a 429 ([f915de4](https://github.com/BeppeTemp/cartographer/commit/f915de463edf12d7d1e4fe871e0da1fc8c46c216))
* cartographer audit last-use ([db3f3b0](https://github.com/BeppeTemp/cartographer/commit/db3f3b0dcf5887dcfed5a5c53119a063605749ee))
* concept_batch authorizes an expand as a write of its id, refused under a drafts-only rule ([f1bc54d](https://github.com/BeppeTemp/cartographer/commit/f1bc54d03cde6b5162550e47a45500d575e8641f))
* concept_batch dry_run and plan_hash ([51ae0ea](https://github.com/BeppeTemp/cartographer/commit/51ae0ea5c40e923831083e28f4f5075a4004df24))
* concept_batch dry_run returns the real call's results and tells write_veto hooks ([51ae0ea](https://github.com/BeppeTemp/cartographer/commit/51ae0ea5c40e923831083e28f4f5075a4004df24))
* concept_batch plan_hash refuses a stale plan ([51ae0ea](https://github.com/BeppeTemp/cartographer/commit/51ae0ea5c40e923831083e28f4f5075a4004df24))
* degraded_rewrite refuses a full rewrite that loses half a page or a section ([d76edc2](https://github.com/BeppeTemp/cartographer/commit/d76edc29f001e332179c8040505232fde7adec77))
* deprecate implicit secret authority of a client token, removed in 0.34 ([16e7d38](https://github.com/BeppeTemp/cartographer/commit/16e7d381d2d3ab481abdbb15f6280cabc50c4a86))
* every search hit carries the type and status of its page ([c8413fa](https://github.com/BeppeTemp/cartographer/commit/c8413fadb3ed39a46f85334475ff288b473ced24))
* expand operation in concept_batch ([f1bc54d](https://github.com/BeppeTemp/cartographer/commit/f1bc54d03cde6b5162550e47a45500d575e8641f))
* flag a shell interpreter used as an MCP stdio command ([ba5ec86](https://github.com/BeppeTemp/cartographer/commit/ba5ec866637d4bd6d1f3cb39a66de3c83b251241))
* force is accepted on a batch write operation and refused on a patch, and the tools/list budget follows the new text ([d76edc2](https://github.com/BeppeTemp/cartographer/commit/d76edc29f001e332179c8040505232fde7adec77))
* gateCount compares escaped_newlines by its Count ([b3876f5](https://github.com/BeppeTemp/cartographer/commit/b3876f55bd4f7098f779d13968bf274abf16a2fd))
* gitWrap previews a call and restores the tree instead of committing ([51ae0ea](https://github.com/BeppeTemp/cartographer/commit/51ae0ea5c40e923831083e28f4f5075a4004df24))
* GuideKB gathers the secrets case of the caller ([bed12f5](https://github.com/BeppeTemp/cartographer/commit/bed12f544e5a9dc1f07cd26679dac9927734013e))
* hook credentials reload per hook and report the ones that kept the previous ([5c998b1](https://github.com/BeppeTemp/cartographer/commit/5c998b1f46c06baa3c9f65453676595a42332807))
* import_session accepts dry_run, plan_hash and reason ([d2201f6](https://github.com/BeppeTemp/cartographer/commit/d2201f674a53b184a1dd16c0d5b3f1ea948c933a))
* import_session begin, add, status and abort ([5eccc56](https://github.com/BeppeTemp/cartographer/commit/5eccc560cc348d00ad16411a995d80aa41ebc6fe))
* import_session commit runs one gate and makes one commit ([d2201f6](https://github.com/BeppeTemp/cartographer/commit/d2201f674a53b184a1dd16c0d5b3f1ea948c933a))
* isolated=1 parameter, confirmation header and request context (WP6) ([c68c06f](https://github.com/BeppeTemp/cartographer/commit/c68c06fcf59dabaf71931815bc0552b4447d5208))
* kb_status flags a mounted foreign tree ([b64598f](https://github.com/BeppeTemp/cartographer/commit/b64598f83a2d378d52326bfd9e8f9491cc5d723d))
* MultiKBServer.SetTokenRoster and the /tokens/last-use route, wired in serveHTTP when authentication is on ([de36643](https://github.com/BeppeTemp/cartographer/commit/de3664325f04d3418aac2af526823b5680c6a905))
* Registry.CredentialFiles and Registry.DegradedCredentials for a reloader's digest and health ([5c998b1](https://github.com/BeppeTemp/cartographer/commit/5c998b1f46c06baa3c9f65453676595a42332807))
* relation views, guide flag, inherited rules and reverse scans restricted to the set (WP7) ([41bf094](https://github.com/BeppeTemp/cartographer/commit/41bf0947f5fc2cbe86ce9238c07bdbac442035e3))
* rotate token files and hook credentials without a restart ([d4cee14](https://github.com/BeppeTemp/cartographer/commit/d4cee1420bfeef8e7347858c207e5f6cb457e60e))
* search hits carry type and status, and the content hash on request ([c8413fa](https://github.com/BeppeTemp/cartographer/commit/c8413fadb3ed39a46f85334475ff288b473ced24))
* search reads every KB of the session with wide ([98951de](https://github.com/BeppeTemp/cartographer/commit/98951def68e69750796c458d4ce2e912b7bec3c2))
* search takes with_hash and adds each returned hit's content_hash ([c8413fa](https://github.com/BeppeTemp/cartographer/commit/c8413fadb3ed39a46f85334475ff288b473ced24))
* secret_list shows which concepts declare secrets ([bb42364](https://github.com/BeppeTemp/cartographer/commit/bb42364268d84fd258b8bdcd9442e215ebd34091))
* secret_list used_by finds who cites a secret ([c2eaabb](https://github.com/BeppeTemp/cartographer/commit/c2eaabbb62f8ed70e5a2ea6798d3da95ed79a87a))
* secretsWarner logs the client tokens that leave secrets implicit at start and on a reload that changes the set ([16e7d38](https://github.com/BeppeTemp/cartographer/commit/16e7d381d2d3ab481abdbb15f6280cabc50c4a86))
* sync_pull answers the contained KBs of a KB only when asked ([fb729dc](https://github.com/BeppeTemp/cartographer/commit/fb729dc4986cb10317cc180e724afbb64d9af2bc))
* the drafts-only rule on concept_move and concept_merge, the closed list of write tools and the Surveyor routes ([fc44b17](https://github.com/BeppeTemp/cartographer/commit/fc44b175ba42cfea583ced4e44f1576c6efe86e9))
* the drafts-only rule on concept_new, concept_write, concept_patch, concept_delete and concept_batch ([92928b2](https://github.com/BeppeTemp/cartographer/commit/92928b2a0acbcc92f73669e21b3c47ab48d8389e))
* the guide names secret_list ([bed12f5](https://github.com/BeppeTemp/cartographer/commit/bed12f544e5a9dc1f07cd26679dac9927734013e))
* the last use of each principal from the audit log, read once per segment ([12b3d1c](https://github.com/BeppeTemp/cartographer/commit/12b3d1c02be36cbaa557260ee4a77de5ed2bdeff))
* the local-state writer takes the file mode ([3b5838f](https://github.com/BeppeTemp/cartographer/commit/3b5838fd70d544c9cca609f480b70e5b8a5e2be8))
* the no-declaration error of secret_resolve names secret_list, and targets has a description ([c2eaabb](https://github.com/BeppeTemp/cartographer/commit/c2eaabbb62f8ed70e5a2ea6798d3da95ed79a87a))
* the same rule for MCP servers declared in a skill or agent frontmatter ([b0f7b7e](https://github.com/BeppeTemp/cartographer/commit/b0f7b7eb8d8f9328ef9b8c7f58ca023f7fb7dff9))
* the server and doctor warn of an admin token on a non-loopback listener ([ef40743](https://github.com/BeppeTemp/cartographer/commit/ef4074345633e51822fef512e5892b0439f2e8d5))
* the server start says when KBs open with the same age identity ([40bded9](https://github.com/BeppeTemp/cartographer/commit/40bded9110da4a690bb7db82e59622c3c71951d8))
* the write gate's refusal of escaped_newlines sends the corrected body as a raw content block ([b3876f5](https://github.com/BeppeTemp/cartographer/commit/b3876f55bd4f7098f779d13968bf274abf16a2fd))
* token_file in the token configuration ([1e374ef](https://github.com/BeppeTemp/cartographer/commit/1e374ef5babc5f656b3664149bc0a86e5f188ce5))
* wideFor orders the related KBs then the rest of the routed set, with the cap and the KBs left out ([98951de](https://github.com/BeppeTemp/cartographer/commit/98951def68e69750796c458d4ce2e912b7bec3c2))

#### Bug Fixes

* a drafts token moves a draft listed in a curated index ([9cef978](https://github.com/BeppeTemp/cartographer/commit/9cef978bcd649915b6f486cf4eae879fe6842afd)), closes [#2816](https://github.com/BeppeTemp/cartographer/issues/2816)
* a KB's log names another KB only to a caller that reaches it, and write tools refuse a reserved-file id before reading it ([83ebe02](https://github.com/BeppeTemp/cartographer/commit/83ebe02faa408ee421c1d94b5f0986d9bf0da288))
* a message with an id and no method, result or error is -32600, not 202 ([7c4de3d](https://github.com/BeppeTemp/cartographer/commit/7c4de3dd04117d76f21553ac391101a6d3dd4eef)), closes [#2820](https://github.com/BeppeTemp/cartographer/issues/2820)
* an identical re-add to an import session is a no-op, and a refused one says what to do ([38eed7b](https://github.com/BeppeTemp/cartographer/commit/38eed7b6610226062ade073f2d850c24c4b7d90b)), closes [#2824](https://github.com/BeppeTemp/cartographer/issues/2824)
* an import_session add of a staged id replaces its staged operations ([ebf94ec](https://github.com/BeppeTemp/cartographer/commit/ebf94ec702c9a6e05fc3dee059aa0ecb3510730f)), closes [#2849](https://github.com/BeppeTemp/cartographer/issues/2849) [#2824](https://github.com/BeppeTemp/cartographer/issues/2824)
* an old sops is reported as a sops failure, not a bad age key ([8663e34](https://github.com/BeppeTemp/cartographer/commit/8663e34edfffa8a5c4d694a73411382ac801c610)), closes [#2826](https://github.com/BeppeTemp/cartographer/issues/2826)
* an unknown argument close to one declared names it ([ac65474](https://github.com/BeppeTemp/cartographer/commit/ac654747b5d9e36bc8f2aee1be9f408de6f4ecc1)), closes [#2850](https://github.com/BeppeTemp/cartographer/issues/2850)
* an unknown argument that differs from a declared one only by underscores names it ([13e0617](https://github.com/BeppeTemp/cartographer/commit/13e06176bb9fc0d93ed30798c44a7e7e747e984c)), closes [#2857](https://github.com/BeppeTemp/cartographer/issues/2857) [#2850](https://github.com/BeppeTemp/cartographer/issues/2850)
* bound the import commit's hold time by counted work, not Windows wall clock ([dd55050](https://github.com/BeppeTemp/cartographer/commit/dd55050be18ecfef1e6d7d04aac3ca8d3148b190)), closes [#2802](https://github.com/BeppeTemp/cartographer/issues/2802)
* call prints the retry delay of a 429 from the attempt limiter ([665f372](https://github.com/BeppeTemp/cartographer/commit/665f372c7fe63e3e0066cd114c54f1984b6bd5e0)), closes [#2815](https://github.com/BeppeTemp/cartographer/issues/2815)
* give the import commit hold-time test a Windows budget ([f6e80ef](https://github.com/BeppeTemp/cartographer/commit/f6e80ef083c3190e699adcce6e9c80eba062e9a2)), closes [#2794](https://github.com/BeppeTemp/cartographer/issues/2794)
* kb_guide of a KB reached read-only is read-only, and read_only_kb names its cause ([ba5a85c](https://github.com/BeppeTemp/cartographer/commit/ba5a85c686ae07f3647fedb9d8d8ff71950f410b)), closes [#2836](https://github.com/BeppeTemp/cartographer/issues/2836)
* no secret error echoes a value ([5129078](https://github.com/BeppeTemp/cartographer/commit/51290780aa719b0d151e5b3d45371270b7b4f813))
* one operation label for every batch refusal, and the finding name on a tool-parameter key ([d5e04dc](https://github.com/BeppeTemp/cartographer/commit/d5e04dce7322d9dc99e2c9bd3481e81dc052b25c)), closes [#2814](https://github.com/BeppeTemp/cartographer/issues/2814)
* the ancestor walk decides a KB the caller cannot read from memory ([df90aff](https://github.com/BeppeTemp/cartographer/commit/df90aff2c196e92795f47463a14146008b975499))
* the audit records a secret tool's arguments only once they are validated ([0d74c9d](https://github.com/BeppeTemp/cartographer/commit/0d74c9d117f62fcebb0949a735e8e55e76a8e47b))
* the instructions name search wide and the left_out KBs; a one-KB search names its KB ([57770b7](https://github.com/BeppeTemp/cartographer/commit/57770b78d60e7b6a5a98087e489e4c0d3cf76136)), closes [#2823](https://github.com/BeppeTemp/cartographer/issues/2823)
* the secrets guide line steers to cartographer run and names reveal as a last resort ([1cce335](https://github.com/BeppeTemp/cartographer/commit/1cce3357879ade6795e33a345497ed6b615e24ce)), closes [#2825](https://github.com/BeppeTemp/cartographer/issues/2825)
* the secrets line and secret_resolve steer every caller to cartographer run ([8ddde1b](https://github.com/BeppeTemp/cartographer/commit/8ddde1b845f1b390b2d12156ef9166d23fd375ba)), closes [#2848](https://github.com/BeppeTemp/cartographer/issues/2848) [#2825](https://github.com/BeppeTemp/cartographer/issues/2825)
* token_file refusals name the file and the rule they break ([8134b36](https://github.com/BeppeTemp/cartographer/commit/8134b36a55dda093d73593d800725fdb2c8e54db)), closes [#2811](https://github.com/BeppeTemp/cartographer/issues/2811)


### Lint & repair

#### Features

* asset_signature flags an existing asset whose bytes do not match its extension ([af19d82](https://github.com/BeppeTemp/cartographer/commit/af19d8239d143572981c81f1de82c59abdc2fd7a))
* CheckSpec.ExplicitRepairOnly and lint.ExplicitRepairOnly keep a fixable check out of the "*" expansion of kb_repair ([3f0404b](https://github.com/BeppeTemp/cartographer/commit/3f0404b993742a33f06895e3b03ba357f54dcb6e))
* escaped_newlines finds a double-encoded body and kb_repair, named explicitly, unescapes it ([3f0404b](https://github.com/BeppeTemp/cartographer/commit/3f0404b993742a33f06895e3b03ba357f54dcb6e))
* internal/personaldata finds email, IBAN and fiscal code ([79b1fb5](https://github.com/BeppeTemp/cartographer/commit/79b1fb518638d383545d5be56e0b8cd8195da44a))
* kb_review flags a skill that reads the server config ([421a51c](https://github.com/BeppeTemp/cartographer/commit/421a51c46993fbfd10d8728ad309cc5093e26095))
* kb_review observes a KB whose instructions reach the agent only through kb_guide ([10a79d4](https://github.com/BeppeTemp/cartographer/commit/10a79d4932591b323a38d267eeb9be35c7b80284))
* observe an agent tools list written in another client's vocabulary ([076efec](https://github.com/BeppeTemp/cartographer/commit/076efec48598a05dae0e348a990d36702ef667a4))
* the instructions_binding_on_demand observation counts the bytes of short-form instructions.md that only kb_guide serves ([10a79d4](https://github.com/BeppeTemp/cartographer/commit/10a79d4932591b323a38d267eeb9be35c7b80284))
* the mcp_shell_command observation (D947) also covers skills and agents ([b0f7b7e](https://github.com/BeppeTemp/cartographer/commit/b0f7b7eb8d8f9328ef9b8c7f58ca023f7fb7dff9))
* the mcp_shell_command observation (D947) for an existing descriptor ([ba5ec86](https://github.com/BeppeTemp/cartographer/commit/ba5ec866637d4bd6d1f3cb39a66de3c83b251241))
* the personal_data check, reported on write and in lint ([bae7ebc](https://github.com/BeppeTemp/cartographer/commit/bae7ebc434012897bac32e9e1e0942228f8f044a))

#### Bug Fixes

* kb_review and lint read the agent, skill, hook, mcp and instructions files of a KB without following a link or reading past the artifact size cap ([076efec](https://github.com/BeppeTemp/cartographer/commit/076efec48598a05dae0e348a990d36702ef667a4))
* personal_data skips an SSH login (local part git) in any shape ([7d1453d](https://github.com/BeppeTemp/cartographer/commit/7d1453db21eb9a604ea8c5f002a2821e0b9d2da0)), closes [#2844](https://github.com/BeppeTemp/cartographer/issues/2844)


### Client & CLI

#### Features

* --url, --token-env and --kb resolve a target with no .cartographer.yaml ([d0d88f3](https://github.com/BeppeTemp/cartographer/commit/d0d88f32c9e1df9754051bdc80b25d8d9ea8e892))
* `isolated` key, `--isolated` flag and its usage errors, list and resolve lines ([edefa49](https://github.com/BeppeTemp/cartographer/commit/edefa49ebac93676033fd8d2091e0caf66a989fa))
* `run` joins the dispatcher, the usage text and the CLI consistency tests ([beaf186](https://github.com/BeppeTemp/cartographer/commit/beaf186c994a6f1641cf956be35faf9a476274fd))
* a 401 in a fixed-scope run with no token says to pass --token-env &lt;VAR&gt; ([9d58cfe](https://github.com/BeppeTemp/cartographer/commit/9d58cfee29b0d99c8ff343f18553e16d3a49227e))
* a binding's exclude also withholds a trade or transversal KB from its folder ([6eb7460](https://github.com/BeppeTemp/cartographer/commit/6eb7460332a5cae78d08c8f884bd26c3e7f63485))
* a client-side rewritten artifact recomputes ApprovalHash with ContentHash ([b5d6916](https://github.com/BeppeTemp/cartographer/commit/b5d691678494340bb7bf37899ff61217563e8065))
* a folder's managed block carries one line that overrides the user-level instructions for the KBs the folder withholds ([4f62501](https://github.com/BeppeTemp/cartographer/commit/4f62501e425735841eb701582af8087bd3107e53))
* a writer that masks known secret values across write boundaries ([8220438](https://github.com/BeppeTemp/cartographer/commit/82204384f121bf110a3b82d84ee5af622efe6610))
* an approval hash that leaves out what does not run ([aafbd1f](https://github.com/BeppeTemp/cartographer/commit/aafbd1fa2523dfc2de620aa7803288b7c5876ecd))
* an approval keeps the files it approved and the diff names the changed ones ([be006a6](https://github.com/BeppeTemp/cartographer/commit/be006a6ef15a5dfa6c5beea8ebedfdb801333be6))
* an approval stands on the approval hash and falls back to the content hash ([1e762a0](https://github.com/BeppeTemp/cartographer/commit/1e762a05a1511addab1e3d50e932f81e52a3f896))
* ApplyOptions.FolderOverride and InstructionsParts.Override render and merge the line, with the hash trigger and the status drift of a block that is the line alone ([4f62501](https://github.com/BeppeTemp/cartographer/commit/4f62501e425735841eb701582af8087bd3107e53))
* ApprovalItems, ApprovalHashFiles and ApprovalHashFilesAs in the contract package ([aafbd1f](https://github.com/BeppeTemp/cartographer/commit/aafbd1fa2523dfc2de620aa7803288b7c5876ecd))
* approvals migrate lazily to the approval hash and nothing is asked again on upgrade ([d091dcf](https://github.com/BeppeTemp/cartographer/commit/d091dcfd8fb0456379165b2bb44b7cb68415df16))
* ApprovalStands and StoredApprovalStands, ApprovalHashScheme for a well-formed stored value ([1e762a0](https://github.com/BeppeTemp/cartographer/commit/1e762a05a1511addab1e3d50e932f81e52a3f896))
* approve --pending asks one [y/N] per MCP descriptor and never approves one under --yes ([1b360bd](https://github.com/BeppeTemp/cartographer/commit/1b360bd78c55390529f550704ed5662d63785313))
* approve --pending reviews MCP descriptors one by one ([1b360bd](https://github.com/BeppeTemp/cartographer/commit/1b360bd78c55390529f550704ed5662d63785313))
* approve and approve --pending record the approval hash with the content hash ([d091dcf](https://github.com/BeppeTemp/cartographer/commit/d091dcfd8fb0456379165b2bb44b7cb68415df16))
* authorize and materialize the approved bytes of a skill script ([b06592a](https://github.com/BeppeTemp/cartographer/commit/b06592a8f6097e50dc54c763db932b27066ec427))
* BuildManifest sets ApprovalHash from the same walk or read as ContentHash ([b5d6916](https://github.com/BeppeTemp/cartographer/commit/b5d691678494340bb7bf37899ff61217563e8065))
* call and mcp resolve a target from flags and environment with no client config ([d0d88f3](https://github.com/BeppeTemp/cartographer/commit/d0d88f32c9e1df9754051bdc80b25d8d9ea8e892))
* call and mcp run with no client config ([9d58cfe](https://github.com/BeppeTemp/cartographer/commit/9d58cfee29b0d99c8ff343f18553e16d3a49227e))
* cartographer approve mcp prints a shell: line after target: ([ba5ec86](https://github.com/BeppeTemp/cartographer/commit/ba5ec866637d4bd6d1f3cb39a66de3c83b251241))
* cartographer approve skill and agent print one shell: line per such server, with its name ([b0f7b7e](https://github.com/BeppeTemp/cartographer/commit/b0f7b7eb8d8f9328ef9b8c7f58ca023f7fb7dff9))
* cmdCall and cmdMCP take --url, --token-env, --kb, --ca-file and --allow-insecure-http and start the bridge with a fixed or narrowed scope ([9d58cfe](https://github.com/BeppeTemp/cartographer/commit/9d58cfee29b0d99c8ff343f18553e16d3a49227e))
* declare and approve the environment a skill script needs ([c57f3ba](https://github.com/BeppeTemp/cartographer/commit/c57f3bad460998d2975f0443e9515d726cf0756c))
* decodePulledArtifact refuses a wrong value of its own scheme and stores the recomputed one ([b5d6916](https://github.com/BeppeTemp/cartographer/commit/b5d691678494340bb7bf37899ff61217563e8065))
* doctor reports admin-token-exposed for the installed service's config file, read as bytes without loading or expanding it ([ef40743](https://github.com/BeppeTemp/cartographer/commit/ef4074345633e51822fef512e5892b0439f2e8d5))
* doctor reports KBs that open with one age identity ([c99e391](https://github.com/BeppeTemp/cartographer/commit/c99e39101d60572d67ace2de1818543f940675f3))
* doctor reports secret targets that moved since an MCP approval ([6660954](https://github.com/BeppeTemp/cartographer/commit/6660954ebea80d1f457ee00e2abe1e0a639a1aba))
* FrontmatterApprovalRegion, the region both frontmatter readers agree on ([aafbd1f](https://github.com/BeppeTemp/cartographer/commit/aafbd1fa2523dfc2de620aa7803288b7c5876ecd))
* kb list shows foreign_tree and scaffold_only ([b64598f](https://github.com/BeppeTemp/cartographer/commit/b64598f83a2d378d52326bfd9e8f9491cc5d723d))
* KeychainReader optional interface of Deps, osKeychain default and the keychain branch of resolver.expand ([283af83](https://github.com/BeppeTemp/cartographer/commit/283af834dc272c2561d1f0c0a149ba8e52b12764))
* launcher routing, last-net guards and the approval preview treat a keychain reference like a secret one ([3e4fe7e](https://github.com/BeppeTemp/cartographer/commit/3e4fe7eb17b92fb16116f09775e91aa16b873a31))
* MCPApproval carries an optional per-file digest list ([be006a6](https://github.com/BeppeTemp/cartographer/commit/be006a6ef15a5dfa6c5beea8ebedfdb801333be6))
* MCPApproval.ApprovalHash, ApproveBound takes it, ApprovedMCPHashes carries it under ApprovalHashKeySuffix ([1e762a0](https://github.com/BeppeTemp/cartographer/commit/1e762a05a1511addab1e3d50e932f81e52a3f896))
* MCPApprovalHash hashes the parsed descriptor, raw bytes when it does not parse ([aafbd1f](https://github.com/BeppeTemp/cartographer/commit/aafbd1fa2523dfc2de620aa7803288b7c5876ecd))
* mcpexec.Resolve launches a descriptor whose only change is requires, through ApprovalHasher ([1e762a0](https://github.com/BeppeTemp/cartographer/commit/1e762a05a1511addab1e3d50e932f81e52a3f896))
* printApprovalDiff says unchanged when the approval stands ([1e762a0](https://github.com/BeppeTemp/cartographer/commit/1e762a05a1511addab1e3d50e932f81e52a3f896))
* read the OS keychain at launch on macOS and Linux ([283af83](https://github.com/BeppeTemp/cartographer/commit/283af834dc272c2561d1f0c0a149ba8e52b12764))
* resolve a script environment with the targets checked before any value is read ([4c6373c](https://github.com/BeppeTemp/cartographer/commit/4c6373c0d956c114626e5017a770a3e7844bcc43))
* start a skill script with its secrets and masked output ([7fa2114](https://github.com/BeppeTemp/cartographer/commit/7fa211418b45cc43d4b5af5443d2041cfb464925))
* status and sync print one line per pending approval ([2cb3af9](https://github.com/BeppeTemp/cartographer/commit/2cb3af971bd33d9cc85422388b0d7eb2705a2a40))
* status lists the subtree of each workspace and the last change names it ([c9a3644](https://github.com/BeppeTemp/cartographer/commit/c9a36448182f83187f4b6746eac08d69a9a37d6c))
* sync fills the approval hash of an approval that still stands, with no prompt ([d091dcf](https://github.com/BeppeTemp/cartographer/commit/d091dcfd8fb0456379165b2bb44b7cb68415df16))
* sync notes the exclude line left out of a tracked file and warns when providers sharing a file disagree on it ([4f62501](https://github.com/BeppeTemp/cartographer/commit/4f62501e425735841eb701582af8087bd3107e53))
* sync stores and reports the subtree of a binding ([c9a3644](https://github.com/BeppeTemp/cartographer/commit/c9a36448182f83187f4b6746eac08d69a9a37d6c))
* sync warns once per exclude entry that matches no lineage, trade or transversal KB ([6eb7460](https://github.com/BeppeTemp/cartographer/commit/6eb7460332a5cae78d08c8f884bd26c3e7f63485))
* the approval preview names a Markdown file the approval does not cover ([d091dcf](https://github.com/BeppeTemp/cartographer/commit/d091dcfd8fb0456379165b2bb44b7cb68415df16))
* the approval preview prints the file diff against the stored list ([be006a6](https://github.com/BeppeTemp/cartographer/commit/be006a6ef15a5dfa6c5beea8ebedfdb801333be6))
* the instructions block of an untracked folder file ends with the reach line ([8e20b77](https://github.com/BeppeTemp/cartographer/commit/8e20b777437e1c0dbe25408dd47e58d034d0f645))
* the keychain reference in an MCP descriptor ([3e4fe7e](https://github.com/BeppeTemp/cartographer/commit/3e4fe7eb17b92fb16116f09775e91aa16b873a31))
* the managed block of an untracked folder file names the KBs it reaches read-only on one line ([8e20b77](https://github.com/BeppeTemp/cartographer/commit/8e20b777437e1c0dbe25408dd47e58d034d0f645))
* the pull asks for descendants per KB, decodes them and retries without the argument on an older server ([fb729dc](https://github.com/BeppeTemp/cartographer/commit/fb729dc4986cb10317cc180e724afbb64d9af2bc))
* the run command ([beaf186](https://github.com/BeppeTemp/cartographer/commit/beaf186c994a6f1641cf956be35faf9a476274fd))
* the server sends the approval hash and the client recomputes it ([b5d6916](https://github.com/BeppeTemp/cartographer/commit/b5d691678494340bb7bf37899ff61217563e8065))
* the shared-age-key check in the doctor findings list, with the docs row ([c99e391](https://github.com/BeppeTemp/cartographer/commit/c99e39101d60572d67ace2de1818543f940675f3))
* the stdio bridge takes a fixed or narrowed KB scope ([e8ef14d](https://github.com/BeppeTemp/cartographer/commit/e8ef14de632ad7aa9b240aaa905c8ef49c03eabc))
* the upgrade scenario parser reads both needs_approval shapes and fails on one it cannot parse ([2cb3af9](https://github.com/BeppeTemp/cartographer/commit/2cb3af971bd33d9cc85422388b0d7eb2705a2a40))
* workspace bind --isolated serves only the binding's own KBs and fails closed without the confirmation ([edefa49](https://github.com/BeppeTemp/cartographer/commit/edefa49ebac93676033fd8d2091e0caf66a989fa))
* workspace bind --subtree serves the stored descendants of a binding read-only ([b5406c2](https://github.com/BeppeTemp/cartographer/commit/b5406c2d348144ecf76e6f51bd8ea1b634bcb94c))
* workspace bind accepts --exclude with --no-lineage and --no-kb, and resolve prints what is withheld here ([6eb7460](https://github.com/BeppeTemp/cartographer/commit/6eb7460332a5cae78d08c8f884bd26c3e7f63485))

#### Bug Fixes

* a dial timeout is never "the server is up", doctor folds the discovered mounts, the read-only refusal names subtree ([f1b2b46](https://github.com/BeppeTemp/cartographer/commit/f1b2b46332ffdb7c45f53e124ba93b74379e6602)), closes [#2819](https://github.com/BeppeTemp/cartographer/issues/2819)
* a hook credential refusal says its class once, the approval diff names the SKILL.md part, doctor says an unreadable server config was skipped ([a836194](https://github.com/BeppeTemp/cartographer/commit/a8361947f74b1b563bcaf0571dae15372df2f055)), closes [#2817](https://github.com/BeppeTemp/cartographer/issues/2817)
* a repo search root that gives no answer is skipped, not waited on ([4945377](https://github.com/BeppeTemp/cartographer/commit/494537706f956fd13b88cc225cd6575086f28835)), closes [#2883](https://github.com/BeppeTemp/cartographer/issues/2883)
* approve --pending refuses before any preview and counts declines apart from failures ([abb559d](https://github.com/BeppeTemp/cartographer/commit/abb559d93315eed1fab7e9cd97287fc3368c8c79)), closes [#2835](https://github.com/BeppeTemp/cartographer/issues/2835)
* call learns the routed endpoint from /health when the config records none ([d0d88f3](https://github.com/BeppeTemp/cartographer/commit/d0d88f32c9e1df9754051bdc80b25d8d9ea8e892))
* clearer client and gate messages for token, refusal and index wording ([622b926](https://github.com/BeppeTemp/cartographer/commit/622b9267f77d636a9c8eab74e4cdddfd75e52418)), closes [#2822](https://github.com/BeppeTemp/cartographer/issues/2822)
* clearer mixed-version and run_env refusal messages ([d831b66](https://github.com/BeppeTemp/cartographer/commit/d831b661e377a62c4870584b232046c4039e0014)), closes [#2813](https://github.com/BeppeTemp/cartographer/issues/2813)
* compare a clone's origin as configured, not after insteadOf rewriting ([4b4f379](https://github.com/BeppeTemp/cartographer/commit/4b4f379ce6ab45e52e8672458b439baf02c11f47)), closes [#2821](https://github.com/BeppeTemp/cartographer/issues/2821)
* connect and reconnect --dry-run honour the sync timer opt-out ([19a5dd8](https://github.com/BeppeTemp/cartographer/commit/19a5dd8b515d86c0c15f3987f4231638cd7376b3)), closes [#2833](https://github.com/BeppeTemp/cartographer/issues/2833)
* connect and reconnect project a workspace-scoped provider into its workspace ([d30a286](https://github.com/BeppeTemp/cartographer/commit/d30a286d338e96f5c144350587828198ee283de0)), closes [#2845](https://github.com/BeppeTemp/cartographer/issues/2845)
* connect names the machine-wide catalogue only when a provider projects one ([b9e43cb](https://github.com/BeppeTemp/cartographer/commit/b9e43cbf37696df572ee9da3611a08f4c3a3fd65)), closes [#2858](https://github.com/BeppeTemp/cartographer/issues/2858)
* disconnect removes the ledgered empty .codex of an untrusted workspace, as its dry run says ([7a557e1](https://github.com/BeppeTemp/cartographer/commit/7a557e1d7b48c15353554f756ae4427f6d56cff5)), closes [#2809](https://github.com/BeppeTemp/cartographer/issues/2809)
* kb create offers no re-authoring after a push refused by a named protected branch ([2745493](https://github.com/BeppeTemp/cartographer/commit/274549372680eac6ad0be2b53bf6c5fc64612659)), closes [#2880](https://github.com/BeppeTemp/cartographer/issues/2880)
* kb reauthor --apply rebases a branch that is only behind, and doctor flags writes authored by the token ([1ed5413](https://github.com/BeppeTemp/cartographer/commit/1ed5413f484006335d2cbf6ef3235516ad006b8a)), closes [#2841](https://github.com/BeppeTemp/cartographer/issues/2841)
* kb reauthor names an unknown KB like kb secrets init, and the docs say what --apply touches ([aae684d](https://github.com/BeppeTemp/cartographer/commit/aae684d6d9eaafcbd97eb156bba9cb2b049d3033)), closes [#2846](https://github.com/BeppeTemp/cartographer/issues/2846) [#2841](https://github.com/BeppeTemp/cartographer/issues/2841)
* kb reauthor re-authors a branch that was never pushed, from the root ([21a696b](https://github.com/BeppeTemp/cartographer/commit/21a696bb738269691ec5d99b96d09c93d1d63a90)), closes [#2863](https://github.com/BeppeTemp/cartographer/issues/2863)
* reconnect keeps the KBs the binding had and disconnects nothing when it cannot rebuild ([81b2851](https://github.com/BeppeTemp/cartographer/commit/81b2851c587081aa8e4e8b3e61e6e773194fbe01)), closes [#2763](https://github.com/BeppeTemp/cartographer/issues/2763)
* reconnect refuses, also in dry run, when the rebuild cannot keep the configured KBs ([322696c](https://github.com/BeppeTemp/cartographer/commit/322696c521cbfe17926673b1ea581c7bd0210ed0)), closes [#2806](https://github.com/BeppeTemp/cartographer/issues/2806) [#2807](https://github.com/BeppeTemp/cartographer/issues/2807)
* report a pending MCP approval once, not once per provider ([03de273](https://github.com/BeppeTemp/cartographer/commit/03de2736edfd14530e0f83039e127239c841b3c9)), closes [#2834](https://github.com/BeppeTemp/cartographer/issues/2834)
* service install backs up an older client config before rewriting it ([db781e7](https://github.com/BeppeTemp/cartographer/commit/db781e73d370aec4cadf74b29119bf356fa05e01)), closes [#2808](https://github.com/BeppeTemp/cartographer/issues/2808)
* sync names upgrade-repair when a stale service runs another binary ([5ba2505](https://github.com/BeppeTemp/cartographer/commit/5ba250502d690d23d772c12abe87ec34e6881679)), closes [#2831](https://github.com/BeppeTemp/cartographer/issues/2831)
* sync no longer hangs on a declared clone whose read never answers ([1bad302](https://github.com/BeppeTemp/cartographer/commit/1bad302cff063b4078b0feb8ab82a265b2692f96)), closes [#2866](https://github.com/BeppeTemp/cartographer/issues/2866)
* sync no longer reads a skipped workspace's instructions file ([9cb540c](https://github.com/BeppeTemp/cartographer/commit/9cb540ca3ccea5a095ca28dd2da7a55b31ad1aac)), closes [#2873](https://github.com/BeppeTemp/cartographer/issues/2873)
* the size warning counts bound regions apart from the reach line ([8e20b77](https://github.com/BeppeTemp/cartographer/commit/8e20b777437e1c0dbe25408dd47e58d034d0f645))
* the unreadable-directory hint names macOS settings on macOS only ([3dfb3d9](https://github.com/BeppeTemp/cartographer/commit/3dfb3d9b4d576fc2d832a242e02caf1b2ba77b49)), closes [#2874](https://github.com/BeppeTemp/cartographer/issues/2874)


### Server & KB

#### Features

* peerKey, the limiter and TokenStore.OnLockout, with the lock check and the failure count the middleware will call ([ab5e564](https://github.com/BeppeTemp/cartographer/commit/ab5e564fd8cd13e6a49752acb5cbc54c6465c1c8))
* RateLimit, TokenStore.SetRateLimit and the exemption of loopback, shared and trusted peers ([f017d16](https://github.com/BeppeTemp/cartographer/commit/f017d16a5077996aa86b4ac04a458ad00f8ba7ff))
* TokenStore.Middleware refuses a locked peer with 429, counts refused bearers on every path and logs each lockout without a value ([f915de4](https://github.com/BeppeTemp/cartographer/commit/f915de463edf12d7d1e4fe871e0da1fc8c46c216))
* TokenStore.Roster lists the live tokens by principal id, with no hash and no value ([de36643](https://github.com/BeppeTemp/cartographer/commit/de3664325f04d3418aac2af526823b5680c6a905))
* auth.rate_limit is off or a mapping of failures, window and shared_addresses, validated at load and in ValidateAuth ([f017d16](https://github.com/BeppeTemp/cartographer/commit/f017d16a5077996aa86b4ac04a458ad00f8ba7ff))
* ImplicitSecretClients lists the kind: client tokens whose rules leave secret authority or secret-file visibility implicit ([f557a93](https://github.com/BeppeTemp/cartographer/commit/f557a93bba8de153237e9a85b415a9f3254a9ef9))
* kbs[].allow_foreign overrides the foreign_tree refusal ([89a42e5](https://github.com/BeppeTemp/cartographer/commit/89a42e55ceeb7a691255843534a1c4fa6b83a134))
* the `writes` rule key, validated at startup and refused on a proxy token's role ([8590c25](https://github.com/BeppeTemp/cartographer/commit/8590c254972b13931a8ba14ab4018d01b9bfefc8))
* AssetHasSignature and CheckAssetAt for the later callers (lint, transfer) ([af19d82](https://github.com/BeppeTemp/cartographer/commit/af19d8239d143572981c81f1de82c59abdc2fd7a))
* BatchWriteOp.Expand creates an expanded concept or expands a flat one ([f50434c](https://github.com/BeppeTemp/cartographer/commit/f50434c8aea8d43e103876cb303579fc2fc2191e))
* CheckAssetFile resolves an owner's asset and judges its bytes ([af19d82](https://github.com/BeppeTemp/cartographer/commit/af19d8239d143572981c81f1de82c59abdc2fd7a))
* detect a foreign code tree and its scaffold-only state ([bf7cf7a](https://github.com/BeppeTemp/cartographer/commit/bf7cf7a5638b2042445ca7742cbcd10e996a2ef9))
* do not mount a code repository that holds only the skeleton of a KB ([89a42e5](https://github.com/BeppeTemp/cartographer/commit/89a42e55ceeb7a691255843534a1c4fa6b83a134))
* kb_status and kb list show a foreign tree ([b64598f](https://github.com/BeppeTemp/cartographer/commit/b64598f83a2d378d52326bfd9e8f9491cc5d723d))
* the byte signatures of the asset types and the error that names the mismatch ([af19d82](https://github.com/BeppeTemp/cartographer/commit/af19d8239d143572981c81f1de82c59abdc2fd7a))
* the personal_data setting: warn, block or off per KB ([28f2ebf](https://github.com/BeppeTemp/cartographer/commit/28f2ebf101ba53080abdce8f8714c3b103f97a7e))
* the svg rule, with UTF-16 and charset handling, joins the signature table ([af19d82](https://github.com/BeppeTemp/cartographer/commit/af19d8239d143572981c81f1de82c59abdc2fd7a))
* WriteConceptBatch creates and expands a concept, or expands an existing one ([f50434c](https://github.com/BeppeTemp/cartographer/commit/f50434c8aea8d43e103876cb303579fc2fc2191e))

#### Bug Fixes

* a batch syncs its files together, not one disk round trip each ([25d0607](https://github.com/BeppeTemp/cartographer/commit/25d060746f422461b4a641dc75ad1b56535c431c)), closes [#2799](https://github.com/BeppeTemp/cartographer/issues/2799)
* a push refusal that names no protected branch is reported as the remote's rule ([fb62d71](https://github.com/BeppeTemp/cartographer/commit/fb62d71f4ff6fc390072705f988019b28eb59dfb)), closes [#2875](https://github.com/BeppeTemp/cartographer/issues/2875)
* secret_set names the minimum sops version when sops rejects its arguments ([f58ddd2](https://github.com/BeppeTemp/cartographer/commit/f58ddd2f553ad833271e1c1142000d82196d86f4)), closes [#2847](https://github.com/BeppeTemp/cartographer/issues/2847) [#2826](https://github.com/BeppeTemp/cartographer/issues/2826)
* the missing age key warning names the credentials directory the server reads ([7a3ab45](https://github.com/BeppeTemp/cartographer/commit/7a3ab4565e6206883210f8093f4369c47fb97d13)), closes [#2861](https://github.com/BeppeTemp/cartographer/issues/2861)
* the push remedy and the docs follow the rules refusal and the unreadable workspace fixes ([dbd0fb0](https://github.com/BeppeTemp/cartographer/commit/dbd0fb0f1e725af384853f898b43478cb1083fda)), closes [#2879](https://github.com/BeppeTemp/cartographer/issues/2879)


### General

#### Features

* a write rule limited to draft pages ([8590c25](https://github.com/BeppeTemp/cartographer/commit/8590c254972b13931a8ba14ab4018d01b9bfefc8))
* **audit:** audit last-use over audit.LastUseFiles with --config and --json ([db3f3b0](https://github.com/BeppeTemp/cartographer/commit/db3f3b0dcf5887dcfed5a5c53119a063605749ee))
* **audit:** FoldLastUse, LastUseFiles (offline, skips a torn final line) and Log.LastUse with its per-segment cache ([12b3d1c](https://github.com/BeppeTemp/cartographer/commit/12b3d1c02be36cbaa557260ee4a77de5ed2bdeff))
* require an environment variable or an operating system for an artifact ([87e86b4](https://github.com/BeppeTemp/cartographer/commit/87e86b419861836bbb3e99b94ac66f86ffdbfed3))
* **sops:** FileRecipients reads the age recipients of a file's clear sops block ([bb42364](https://github.com/BeppeTemp/cartographer/commit/bb42364268d84fd258b8bdcd9442e215ebd34091))
* **sops:** SharedKeys groups key bindings by any shared public key ([40bded9](https://github.com/BeppeTemp/cartographer/commit/40bded9110da4a690bb7db82e59622c3c71951d8))

#### Bug Fixes

* git add -A waits for a foreign index.lock that clears ([8150e92](https://github.com/BeppeTemp/cartographer/commit/8150e92737f54b1d283f94d0784b34ead76473c5)), closes [#2776](https://github.com/BeppeTemp/cartographer/issues/2776)
* make the TestFetchGit git helper hermetic and diagnostic ([ce2a9ae](https://github.com/BeppeTemp/cartographer/commit/ce2a9aec8272e5055edb90e71a8ae08f11e36512)), closes [#2779](https://github.com/BeppeTemp/cartographer/issues/2779)
* wait for the cloning phase before the listen-first test polls /health ([a53eef9](https://github.com/BeppeTemp/cartographer/commit/a53eef9a4193271186a8befad0afc1427cbf32ad)), closes [#2791](https://github.com/BeppeTemp/cartographer/issues/2791)

## [0.32.0](https://github.com/BeppeTemp/cartographer/compare/v0.31.0...v0.32.0) (2026-12-11)


### ⚠ BREAKING CHANGES

* **mcp:** a Surveyor's token must declare `kind: surveyor`, which only the YAML `auth.tokens` list can carry (the flat CARTOGRAPHER_TOKENS form and the Helm `tokens.existingSecret` path cannot); a token with no kind is refused with `403 wrong_token_kind` on the Surveyor routes until it does.

### Atlas

#### Features

* the KB map draws the KBs a KB contains ([29c9d45](https://github.com/BeppeTemp/cartographer/commit/29c9d4535547b87b2d9b69c76a7ac3989045eb35))

#### Bug Fixes

* a concept deep link opens its sheet at 390 px and the top bar fits ([ef7523c](https://github.com/BeppeTemp/cartographer/commit/ef7523c675658f6466f466eea693896dd5578465)), closes [#2611](https://github.com/BeppeTemp/cartographer/issues/2611)
* a KB map tree that scrolls shows a scrollbar and an edge fade ([44061f0](https://github.com/BeppeTemp/cartographer/commit/44061f0cf4324b74fc8454730587986ff493e1fd)), closes [#2755](https://github.com/BeppeTemp/cartographer/issues/2755) [#2747](https://github.com/BeppeTemp/cartographer/issues/2747)
* a link to an unknown KB says it fell back to the first one ([9f40766](https://github.com/BeppeTemp/cartographer/commit/9f4076649fa2621eaa90f8806f630b982c49f63d)), closes [#2612](https://github.com/BeppeTemp/cartographer/issues/2612)
* Activity row names the author of its time, earlier authors apart ([92c1dfb](https://github.com/BeppeTemp/cartographer/commit/92c1dfbf8ad857eae51435799dd31c45374caaf9))
* every live tick refetches the whole lint report and the status ([9fefce0](https://github.com/BeppeTemp/cartographer/commit/9fefce06c7e7961a3508b71223101c2ad2965a3a))
* history entries and the page title do not follow the view ([88959d7](https://github.com/BeppeTemp/cartographer/commit/88959d763ce5fb8cb3a85698a6ae10ba31ce583e)), closes [#2623](https://github.com/BeppeTemp/cartographer/issues/2623)
* KB map cards have one layout, a labelled activity bar and reserved space for late data ([84588e8](https://github.com/BeppeTemp/cartographer/commit/84588e8ee88e3a0d158adb2bc8fbd3a7272ee2e5)), closes [#2724](https://github.com/BeppeTemp/cartographer/issues/2724)
* Meridian copy, unknown scope and a missing concept's tabs ([22eaf5f](https://github.com/BeppeTemp/cartographer/commit/22eaf5fbf2096e9a54326727fd8b2f4f72049b46)), closes [#2624](https://github.com/BeppeTemp/cartographer/issues/2624)
* page headers no longer nest block elements inside a paragraph ([b29e333](https://github.com/BeppeTemp/cartographer/commit/b29e33343e09cfb5e03f06428b0e21fb113a8024)), closes [#2610](https://github.com/BeppeTemp/cartographer/issues/2610)
* serve the static assets gzipped and keep code the first load does not need out of it ([29514b8](https://github.com/BeppeTemp/cartographer/commit/29514b811b8a3e99b9dd81b60277043c417ee82a)), closes [#2620](https://github.com/BeppeTemp/cartographer/issues/2620)
* Settings no longer crashes on a client report with null lists ([e373448](https://github.com/BeppeTemp/cartographer/commit/e373448e86c35fab7257cc3d5443812e7d62c433)), closes [#2609](https://github.com/BeppeTemp/cartographer/issues/2609)
* Settings tabs in the URL, the right shortcut hint and clearer copy ([42e2182](https://github.com/BeppeTemp/cartographer/commit/42e21825fba65ddd62731560121e080ff6a87793)), closes [#2613](https://github.com/BeppeTemp/cartographer/issues/2613)
* the a11y check of the activity, work and health pages waits for the loading shape to go ([c40baaf](https://github.com/BeppeTemp/cartographer/commit/c40baaf835bc23a8136abefb18303923baff22fd)), closes [#2595](https://github.com/BeppeTemp/cartographer/issues/2595)
* the KB map keeps every KB of a wide hierarchy visible, and Extensions is a rail section of its own ([a3608a5](https://github.com/BeppeTemp/cartographer/commit/a3608a5615f397f50af80ec56a296ba22a4af8a7)), closes [#2747](https://github.com/BeppeTemp/cartographer/issues/2747) [#2748](https://github.com/BeppeTemp/cartographer/issues/2748) [#2724](https://github.com/BeppeTemp/cartographer/issues/2724)
* the palette's instant matches miss pages hidden in clusters and flicker ([d852a81](https://github.com/BeppeTemp/cartographer/commit/d852a81e1719343ff561cba3d43156dd25e016b1)), closes [#2622](https://github.com/BeppeTemp/cartographer/issues/2622)
* Type and Status filters are wrong on a clustered KB ([50ac31f](https://github.com/BeppeTemp/cartographer/commit/50ac31f698ae6781743d08f2a8e4fe26c771c707)), closes [#2618](https://github.com/BeppeTemp/cartographer/issues/2618)
* Work, Activity and Health filters are lost on the way to a concept and back ([469ac7f](https://github.com/BeppeTemp/cartographer/commit/469ac7fcb5a4161e5ee0b83a5e7435b3cc06f471)), closes [#2619](https://github.com/BeppeTemp/cartographer/issues/2619)


### MCP tools

#### Features

* `inherit: true` in SKILL.md marks a skill a projection carries (contract.InheritOf) ([3ab7d57](https://github.com/BeppeTemp/cartographer/commit/3ab7d57db4ab5e5aada5a061fd1293b62353af8c))
* `lineage` on the search schema, the merged answer, the miss, the surfaced stamps and the audit resources of a lineage call ([f7eb884](https://github.com/BeppeTemp/cartographer/commit/f7eb8848a0c77dbc8ca7a08bba019eab31ed0166))
* `subtree` on the search schema, the `subtree` field of the lineage block, the plan carrying the descendants ([4437413](https://github.com/BeppeTemp/cartographer/commit/4437413f90123823286ca918df2703cd7eda3471))
* a plugin tool is a whole-KB tool classified by its writes flag, and its kb.call is the caller's own dispatch ([595e19d](https://github.com/BeppeTemp/cartographer/commit/595e19ddef93ba2a3d04e58e7c28eb24cee6619d))
* chainFor and adminChainFor, the one function the server surfaces call for the chain ([71b6a5b](https://github.com/BeppeTemp/cartographer/commit/71b6a5b5f2d342a471dfb7ba23b6169bb2eb7053))
* Deps.SignerFor gives a projected ancestor's key to the pull of its descendant ([3ab7d57](https://github.com/BeppeTemp/cartographer/commit/3ab7d57db4ab5e5aada5a061fd1293b62353af8c))
* kb_guide and the initialize guide carry the rules a KB inherits ([ebcbc80](https://github.com/BeppeTemp/cartographer/commit/ebcbc8019f9bd1feed89ed0c5888fc5e1e9ea42b))
* kb_repair plans findings filtered by the caller's rights on the KBs they name ([64489d3](https://github.com/BeppeTemp/cartographer/commit/64489d36046e1a9a25229463c80323d96fb8b6ca))
* kb_repair turns text references into cross-KB links ([64489d3](https://github.com/BeppeTemp/cartographer/commit/64489d36046e1a9a25229463c80323d96fb8b6ca))
* kb_status carries relations (depends_on, dependents) ([8703ec6](https://github.com/BeppeTemp/cartographer/commit/8703ec60f96695c9dd5052711dbe151df0dba7fe)), closes [#2466](https://github.com/BeppeTemp/cartographer/issues/2466)
* kb_status relations also name the KBs a KB contains and is contained by ([405a9fe](https://github.com/BeppeTemp/cartographer/commit/405a9fe00434c3959bcadb3bbc5c7f79c1e8ccf9))
* kb_status tells an agent which KBs a KB depends on and which depend on it ([8703ec6](https://github.com/BeppeTemp/cartographer/commit/8703ec60f96695c9dd5052711dbe151df0dba7fe))
* merge the passes of a lineage search in rank order ([eaaad97](https://github.com/BeppeTemp/cartographer/commit/eaaad9762d64a3101aabe678140d6d98f3d8e0dc))
* relations.contains and relations.contained_by in kb_status ([405a9fe](https://github.com/BeppeTemp/cartographer/commit/405a9fe00434c3959bcadb3bbc5c7f79c1e8ccf9)), closes [#2466](https://github.com/BeppeTemp/cartographer/issues/2466)
* search reads a KB and its ancestors in one call with lineage ([f7eb884](https://github.com/BeppeTemp/cartographer/commit/f7eb8848a0c77dbc8ca7a08bba019eab31ed0166))
* search reads a KB and the KBs it groups in one call with subtree ([4437413](https://github.com/BeppeTemp/cartographer/commit/4437413f90123823286ca918df2703cd7eda3471))
* sync_pull carries a KB's ancestor chain and what its unreadable ancestors project ([3ab7d57](https://github.com/BeppeTemp/cartographer/commit/3ab7d57db4ab5e5aada5a061fd1293b62353af8c))
* the initialize guide and the managed block name at most 50 KBs, the rest on demand ([18e38ee](https://github.com/BeppeTemp/cartographer/commit/18e38ee25be782ee98c49419eef1afb1ce0f13e8))
* the initialize guide renders at most 50 KBs and one sentence for the rest ([18e38ee](https://github.com/BeppeTemp/cartographer/commit/18e38ee25be782ee98c49419eef1afb1ce0f13e8))
* the KBs a lineage search reads for a caller ([cd3cd5d](https://github.com/BeppeTemp/cartographer/commit/cd3cd5d1162dacb9f35ea9016832554c945d26d6))
* the KBs a subtree search reads, alone or with the lineage ([8a56945](https://github.com/BeppeTemp/cartographer/commit/8a56945a76f650e03e219e63644a2070195eba89))
* the tools of server.star are served as &lt;plugin&gt;_&lt;tool&gt; on the KBs of the pin (dormant) ([595e19d](https://github.com/BeppeTemp/cartographer/commit/595e19ddef93ba2a3d04e58e7c28eb24cee6619d))

#### Bug Fixes

* /health runs no git on the request path ([71f129c](https://github.com/BeppeTemp/cartographer/commit/71f129cc2de747addccd866dd768afb4d2874ae9)), closes [#2572](https://github.com/BeppeTemp/cartographer/issues/2572)
* a broken cross-KB link names its remedy, and kb_guide on an unreadable KB answers neutrally ([7cce879](https://github.com/BeppeTemp/cartographer/commit/7cce8791cec7d1f01c20068015ed19052aac1421)), closes [#2709](https://github.com/BeppeTemp/cartographer/issues/2709)
* a caller who reads part of a KB is ranked on what it reads ([ea7bcf1](https://github.com/BeppeTemp/cartographer/commit/ea7bcf117eab606babf041d97f2ec2d4da987124))
* a component route admits an explicit list of token kinds ([44bdc60](https://github.com/BeppeTemp/cartographer/commit/44bdc6072bc3d0d2e67a8387d11d88d1dada387b))
* a projected ancestor's instructions are the same through every carrier KB ([6d2e311](https://github.com/BeppeTemp/cartographer/commit/6d2e3116b77a647ad3e568b9eb5c3f34bbc4f24d)), closes [#2714](https://github.com/BeppeTemp/cartographer/issues/2714)
* a sibling KB that cannot be inspected leaves the others' relations available ([b501f2b](https://github.com/BeppeTemp/cartographer/commit/b501f2b81994efbae53e5dcaa0f4d4acc31bc957)), closes [#2738](https://github.com/BeppeTemp/cartographer/issues/2738)
* a stable /api/v1 field that is removed, renamed or retyped turns a test red ([ef69943](https://github.com/BeppeTemp/cartographer/commit/ef699437c082891f6f689aaf810966fb0fc9f33c)), closes [#2576](https://github.com/BeppeTemp/cartographer/issues/2576)
* a test fails when the generated instructions name a tool, skill or command that does not exist ([ddc594d](https://github.com/BeppeTemp/cartographer/commit/ddc594d995562b0fdfdca915bc9261d3a145a186)), closes [#2574](https://github.com/BeppeTemp/cartographer/issues/2574)
* bound the background repairs of all KBs ([bc362a7](https://github.com/BeppeTemp/cartographer/commit/bc362a72e8959e3d0bf582df7b9f80617c85fa2b)), closes [#2573](https://github.com/BeppeTemp/cartographer/issues/2573)
* bound the values the audit trail records ([3547bb8](https://github.com/BeppeTemp/cartographer/commit/3547bb8d01b518556cb95a7b0eeb1c641a28259b))
* concept_list has no upper cap on limit ([68c819b](https://github.com/BeppeTemp/cartographer/commit/68c819be72f515efe5222161e29dbb286b75c161)), closes [#2656](https://github.com/BeppeTemp/cartographer/issues/2656)
* concept_read rev of a commit the caller cannot see is not found ([6c13bdc](https://github.com/BeppeTemp/cartographer/commit/6c13bdc01108e60bf4d215a77a2304b09f35dc5d)), closes [#2591](https://github.com/BeppeTemp/cartographer/issues/2591)
* expand path placeholders in stdio descriptors and bind them into the approval ([4eb64ff](https://github.com/BeppeTemp/cartographer/commit/4eb64ff8c217983cb09daebcb64c98f707dfabf6))
* graph_neighbors has no cap and concept_list no offset ([8d23c6d](https://github.com/BeppeTemp/cartographer/commit/8d23c6d17de72d805b76c34e9a95a2895b698d42))
* kb_status shows unresolved contained KBs, and a KB on an empty remote knows its origin HEAD ([8a91fd4](https://github.com/BeppeTemp/cartographer/commit/8a91fd4bc1df95440f2ac18058bc0580ffd1e915)), closes [#2727](https://github.com/BeppeTemp/cartographer/issues/2727)
* keep the commit cursor and the readable-KB verdicts per caller ([4909081](https://github.com/BeppeTemp/cartographer/commit/49090815851ec00b6622421c0fbc6ee976c282f0))
* lineage search names the KB of a related row, and the list tools state their caps ([1228dd4](https://github.com/BeppeTemp/cartographer/commit/1228dd4b98385705e72f69f0edfc94eae7d1d16a)), closes [#2708](https://github.com/BeppeTemp/cartographer/issues/2708)
* one contained KB that cannot be read leaves its parent and siblings resolved ([172e6d5](https://github.com/BeppeTemp/cartographer/commit/172e6d5367aaca32e0276e586e0b690667c9e5fa)), closes [#2754](https://github.com/BeppeTemp/cartographer/issues/2754) [#2738](https://github.com/BeppeTemp/cartographer/issues/2738)
* relations and inheritance read another KB's settings only for a whole-KB reader ([0199d5f](https://github.com/BeppeTemp/cartographer/commit/0199d5f7df25defe05e8236247767dd41faeb45d))
* search results carry no score for a caller that reads part of a KB ([1112291](https://github.com/BeppeTemp/cartographer/commit/11122919c43f5486ad19df200922d99daa9e0edd))
* secrets: none also covers templates, conflict edits and moved artifacts ([11fa960](https://github.com/BeppeTemp/cartographer/commit/11fa9605fbacb924c4e6499d47f1d0a41d979e31))
* TestAPIEvents_Caps waits on the stream slot release ([5793d47](https://github.com/BeppeTemp/cartographer/commit/5793d4719ffa7aab59fa4c17c6a4b8f01048f27e)), closes [#2596](https://github.com/BeppeTemp/cartographer/issues/2596)
* the initialize guide puts each KB's rule pointers and inherited rules before the shared text ([07cec4b](https://github.com/BeppeTemp/cartographer/commit/07cec4bf18e66008640d2038d8c6d89c37870123)), closes [#2713](https://github.com/BeppeTemp/cartographer/issues/2713)
* the startup guide resolves the hierarchy once per request and caps its size ([99cfdfb](https://github.com/BeppeTemp/cartographer/commit/99cfdfb33e038dd9bf69f5ec7853a9a9069260b3)), closes [#2739](https://github.com/BeppeTemp/cartographer/issues/2739)
* the startup guide tells an agent where its KBs sit in the hierarchy ([836cef6](https://github.com/BeppeTemp/cartographer/commit/836cef6b386468e8f8afed6906caed998f7afb29)), closes [#2725](https://github.com/BeppeTemp/cartographer/issues/2725)
* the ui_url leak test matches the URL, not a bare port digit run ([7625f10](https://github.com/BeppeTemp/cartographer/commit/7625f10f0148e66858fdaa5d8ff4b9017ff30128)), closes [#2730](https://github.com/BeppeTemp/cartographer/issues/2730)
* wait on the push-health refresher's exit in its test ([cdcab0b](https://github.com/BeppeTemp/cartographer/commit/cdcab0b91f1248f303c3de99ca3aff359b683d6b)), closes [#2601](https://github.com/BeppeTemp/cartographer/issues/2601)


### Lint & repair

#### Features

* kb_text_cross_ref carries the fix link_text_ref, so kb_repair accepts the check ([64489d3](https://github.com/BeppeTemp/cartographer/commit/64489d36046e1a9a25229463c80323d96fb8b6ca))
* kb_text_cross_ref finds a text reference to a page of another mounted KB ([15b0076](https://github.com/BeppeTemp/cartographer/commit/15b0076c4719d85f26ee86524f68c1fc91764526))
* kb_text_cross_ref reports a text reference whose target page exists, shown to a caller who reads the target KB ([15b0076](https://github.com/BeppeTemp/cartographer/commit/15b0076c4719d85f26ee86524f68c1fc91764526))

#### Bug Fixes

* a hand-made folder with a reserved Map name is reported, not silently skipped ([28141d1](https://github.com/BeppeTemp/cartographer/commit/28141d16062b6fe92e5e328102b92689be6e0506)), closes [#2710](https://github.com/BeppeTemp/cartographer/issues/2710)
* contains is linted, capped and documented like depends_on ([6a22529](https://github.com/BeppeTemp/cartographer/commit/6a22529c695a309c58febc5662bbb2060dad18df)), closes [#2740](https://github.com/BeppeTemp/cartographer/issues/2740)
* kb_repair writes the missing index of an expanded folder ([cc34261](https://github.com/BeppeTemp/cartographer/commit/cc34261e12decdbfcd701a4a611f37096bb69bb7)), closes [#2687](https://github.com/BeppeTemp/cartographer/issues/2687)


### Client & CLI

#### Features

* a nearer KB's directive wins unless an ancestor locked it ([6780716](https://github.com/BeppeTemp/cartographer/commit/6780716d9a6b1eeec38d2216bdd0fb30dc817010))
* a trade KB reaches every folder, below the folder's own KBs ([539c8ec](https://github.com/BeppeTemp/cartographer/commit/539c8ecade6861c160e1f9bcefcdabe2cf42f725))
* an inherited KB brings only its marked skills, under one cap per block ([eb854da](https://github.com/BeppeTemp/cartographer/commit/eb854da354a80d3d88f009ebbb339e7ac6e3c61c))
* pullTarget decodes `inheritance` and admits projected skills in the projections that hold the KB ([0824e85](https://github.com/BeppeTemp/cartographer/commit/0824e85fb92c87edd6f905da7685f9f01a30f4ef))
* ResolveInheritance and Precedence in internal/provisioning ([0824e85](https://github.com/BeppeTemp/cartographer/commit/0824e85fb92c87edd6f905da7685f9f01a30f4ef))
* the managed block lists at most 50 KBs and one sentence for the rest ([18e38ee](https://github.com/BeppeTemp/cartographer/commit/18e38ee25be782ee98c49419eef1afb1ce0f13e8))
* the nearest KB wins a same-named skill along a lineage ([0824e85](https://github.com/BeppeTemp/cartographer/commit/0824e85fb92c87edd6f905da7685f9f01a30f4ef))

#### Bug Fixes

* a derived repository is applied only after the operator accepts it ([1740d66](https://github.com/BeppeTemp/cartographer/commit/1740d66c0c5a6f9fdb7a3d61c5f4a083f75f43da))
* a held KB keeps its files in a bound folder ([917c45a](https://github.com/BeppeTemp/cartographer/commit/917c45a1225f767e5de9973e34d7ba8840512ce3)), closes [#2583](https://github.com/BeppeTemp/cartographer/issues/2583)
* a lineage KB the token reads only in part is left out of the binding, not a failed sync ([59991bd](https://github.com/BeppeTemp/cartographer/commit/59991bda8a926f0009f36c05de065b5d0ba10ab6)), closes [#2760](https://github.com/BeppeTemp/cartographer/issues/2760)
* a plugin command's kb.call holds every KB it names to the client's set ([4cdc006](https://github.com/BeppeTemp/cartographer/commit/4cdc0061e90c06e48f36f854e1a2dd3ec6e72e11))
* a projected ancestor's inherited skill is not reported as unbound residue ([36a6f52](https://github.com/BeppeTemp/cartographer/commit/36a6f52af6726bb2440eacb2e42178155de22ebf)), closes [#2715](https://github.com/BeppeTemp/cartographer/issues/2715)
* an agent's providers field is read once for its approval and its translation ([54a110a](https://github.com/BeppeTemp/cartographer/commit/54a110ad972a6ae379b62c873d8ff078edfbe541))
* an idle sync does not report writing the MCP entry of a config with a UTF-8 BOM ([b8fe785](https://github.com/BeppeTemp/cartographer/commit/b8fe785a568282fcdcb8e5ccc705c214e29b83e0)), closes [#2711](https://github.com/BeppeTemp/cartographer/issues/2711)
* bind the resolved placeholder paths into the approval of what runs ([d1fab14](https://github.com/BeppeTemp/cartographer/commit/d1fab146e8a1676f0dc9118eeea6c233afa9fc8c))
* every printed approve command is built from plain words only ([e6dad77](https://github.com/BeppeTemp/cartographer/commit/e6dad77c736e9a8427551b5977afcc460f102cd1))
* one unusable client config aborts the whole sync, and the advice says to delete it ([90de92d](https://github.com/BeppeTemp/cartographer/commit/90de92d8ebe3171e87cd89aea63d5dd961903d66))
* paths list names the KBs that declare a key, not only the ones citing it ([c86949a](https://github.com/BeppeTemp/cartographer/commit/c86949ae6b99b5b754661f1a4d960ddfa35b3726)), closes [#2562](https://github.com/BeppeTemp/cartographer/issues/2562)
* report an MCP descriptor skipped for an unresolved placeholder by name ([25dd172](https://github.com/BeppeTemp/cartographer/commit/25dd172aa1d5fd5c6349832a65ce75bdba17ef8d)), closes [#2561](https://github.com/BeppeTemp/cartographer/issues/2561)
* status says in_sync when the MCP entry is missing from the client config ([81687df](https://github.com/BeppeTemp/cartographer/commit/81687dfc719eca8d46782646aacd764e52694dfa)), closes [#2664](https://github.com/BeppeTemp/cartographer/issues/2664)
* status shows an artifact held for changed placeholder paths ([85686eb](https://github.com/BeppeTemp/cartographer/commit/85686eba842bfe704a7b9283e6956dc35925b08f)), closes [#2560](https://github.com/BeppeTemp/cartographer/issues/2560)
* sync can discard a client's own write to a shared config file ([afbce53](https://github.com/BeppeTemp/cartographer/commit/afbce539a4394ef742e0805a79de9038deec88a0))
* sync leaves an unchanged OpenCode plugin file alone ([0b4766f](https://github.com/BeppeTemp/cartographer/commit/0b4766f75715562629fb873fa56f79dd03cad59c)), closes [#2587](https://github.com/BeppeTemp/cartographer/issues/2587)
* sync no longer rewrites the synthetic hook files when nothing changed ([1d41119](https://github.com/BeppeTemp/cartographer/commit/1d411191843f090afdc062deb5ec353394dfdb57)), closes [#2571](https://github.com/BeppeTemp/cartographer/issues/2571)
* sync says why an agent with a providers: block waits for approval ([7931e71](https://github.com/BeppeTemp/cartographer/commit/7931e71e319592124b5e94d4cc9932e063c69df9)), closes [#2706](https://github.com/BeppeTemp/cartographer/issues/2706)
* sync writes only over what its lockfile records ([027003b](https://github.com/BeppeTemp/cartographer/commit/027003ba7b68a46b5bc633870ca24d54354821cd))
* sync-timer accepts a sub-minute interval and writes through a symlink; approve and status print generic commands ([b4385c7](https://github.com/BeppeTemp/cartographer/commit/b4385c702a320b0c3b405f5fe2b04f03b9551eff)), closes [#2638](https://github.com/BeppeTemp/cartographer/issues/2638)
* the update check reads one page of releases, retries a failed lookup every start and hides a failed refresh ([230680c](https://github.com/BeppeTemp/cartographer/commit/230680c5dc1cc1beada5bad3973588fc368ab3d7)), closes [#2637](https://github.com/BeppeTemp/cartographer/issues/2637)
* workspace accept prints its own usage, and disconnect names an unreadable client config ([2119f32](https://github.com/BeppeTemp/cartographer/commit/2119f32198a5396674338a4499a502f5e1175751)), closes [#2712](https://github.com/BeppeTemp/cartographer/issues/2712)


### Server & KB

#### Features

* a KB declares whether it projects to its descendants' readers ([71d8e30](https://github.com/BeppeTemp/cartographer/commit/71d8e30f32b3a7bc48068a19999f557da7d9bc92))
* a plugin's server side can carry a script, server.star (dormant) ([#2592](https://github.com/BeppeTemp/cartographer/issues/2592)) ([d3e0d84](https://github.com/BeppeTemp/cartographer/commit/d3e0d843c54979be865fd5810b3b53e8fcc6d383))
* descent in settings.yaml, read from the default branch with depends_on ([71d8e30](https://github.com/BeppeTemp/cartographer/commit/71d8e30f32b3a7bc48068a19999f557da7d9bc92))
* ExtractTextRefs finds &lt;kb&gt;:&lt;id&gt; tokens and the graph view keeps them ([15b0076](https://github.com/BeppeTemp/cartographer/commit/15b0076c4719d85f26ee86524f68c1fc91764526))
* resolve and lint the KBs a KB contains ([9b0b61a](https://github.com/BeppeTemp/cartographer/commit/9b0b61a077c3ade585623a98b3826d626ee04853)), closes [#2468](https://github.com/BeppeTemp/cartographer/issues/2468)
* settings.yaml accepts contains, read from the default branch like depends_on ([926ebd1](https://github.com/BeppeTemp/cartographer/commit/926ebd16f7dcc33e270e728a04ae898fbc8e8c1f)), closes [#2468](https://github.com/BeppeTemp/cartographer/issues/2468)
* the ancestor chain of a KB and what each ancestor hands down to the caller ([71b6a5b](https://github.com/BeppeTemp/cartographer/commit/71b6a5b5f2d342a471dfb7ba23b6169bb2eb7053))
* the descendants of a KB in order of distance, for one caller ([e411944](https://github.com/BeppeTemp/cartographer/commit/e411944f99276e974a100791cc8a77ce95dc6b56))

#### Bug Fixes

* a dated list item is not a repeated_fact ([4ca8f45](https://github.com/BeppeTemp/cartographer/commit/4ca8f45d0401b96be73e752557add70ecaaa834c)), closes [#2565](https://github.com/BeppeTemp/cartographer/issues/2565)
* a frontmatter list that opens with a comment reads as empty ([e0465ac](https://github.com/BeppeTemp/cartographer/commit/e0465ac39641e93ae46e659f0bb380849a786879))
* a full reindex keeps deleted concepts in the search index ([8d33311](https://github.com/BeppeTemp/cartographer/commit/8d33311c53fb090c1ebbe6fefb41a936b2e44b17)), closes [#2640](https://github.com/BeppeTemp/cartographer/issues/2640)
* a pending settings realign rebases onto a remote edit of settings.yaml instead of blocking writes ([bc78117](https://github.com/BeppeTemp/cartographer/commit/bc781170851d469ed1874a2845be9d125092fd19)), closes [#2728](https://github.com/BeppeTemp/cartographer/issues/2728)
* frontmatter round-trip loses list items, flow tails, quoted and multi-line scalars ([18a4102](https://github.com/BeppeTemp/cartographer/commit/18a410274d48d3b4796b13a59f3d5e4641763da0)), closes [#2641](https://github.com/BeppeTemp/cartographer/issues/2641)
* kb create and kb attach set origin/HEAD from the remote on any git version ([1d976c1](https://github.com/BeppeTemp/cartographer/commit/1d976c192b7e9c8fde84b786260efd25611d3c60)), closes [#2743](https://github.com/BeppeTemp/cartographer/issues/2743)
* kb secrets init accepts a post-quantum age recipient ([833c2c0](https://github.com/BeppeTemp/cartographer/commit/833c2c0eaf4bdefc69a43c2fbfdfc54fd38d9e65)), closes [#2717](https://github.com/BeppeTemp/cartographer/issues/2717)
* lead the kb-answer description with the procedure question ([743f92d](https://github.com/BeppeTemp/cartographer/commit/743f92de7afa43495e671a2516c7e1916a32365b)), closes [#2679](https://github.com/BeppeTemp/cartographer/issues/2679)
* name a missing git binary instead of blaming the repository ([763aeb3](https://github.com/BeppeTemp/cartographer/commit/763aeb3ec45c14608be762ebaa69b9e52838db6e)), closes [#2680](https://github.com/BeppeTemp/cartographer/issues/2680)
* refuse a write to a KB with open conflicts inside the sync freshness window ([ce47d9e](https://github.com/BeppeTemp/cartographer/commit/ce47d9e142a156c86ff7fc801395185e35011d02)), closes [#2605](https://github.com/BeppeTemp/cartographer/issues/2605)
* resolving a conflict keeps the unrelated uncommitted edits in the clone ([40ac66f](https://github.com/BeppeTemp/cartographer/commit/40ac66f4c6a7d0b07bf04f86fbc17f44ef4bb62d)), closes [#2607](https://github.com/BeppeTemp/cartographer/issues/2607)
* search keeps punctuation in SQLite terms and the in-memory ranking has no IDF ([5e59a16](https://github.com/BeppeTemp/cartographer/commit/5e59a161b2493b91304ea83bbf4f198b8be602bb)), closes [#2643](https://github.com/BeppeTemp/cartographer/issues/2643)
* secrets reference states the real secret_set requirement ([876ba11](https://github.com/BeppeTemp/cartographer/commit/876ba11b3959942685e9022647a3b8407cc1ba34)), closes [#2580](https://github.com/BeppeTemp/cartographer/issues/2580)
* settings.yaml realign does not append again a key the file already has commented ([f076b9e](https://github.com/BeppeTemp/cartographer/commit/f076b9e8d0c5411aafa4c4cac00915e909ae6ac3)), closes [#2723](https://github.com/BeppeTemp/cartographer/issues/2723)
* sync no longer commits conflict markers when the autostash re-apply conflicts ([1cd3886](https://github.com/BeppeTemp/cartographer/commit/1cd3886cc516a27d75e0a492a8648e9164216988)), closes [#2604](https://github.com/BeppeTemp/cartographer/issues/2604)
* tel:, sms: and data: links read as concept ids, and two fence rules disagree on headings ([d8d7749](https://github.com/BeppeTemp/cartographer/commit/d8d7749041b8c25ae1e7d86f424278a84217d8a8)), closes [#2642](https://github.com/BeppeTemp/cartographer/issues/2642)
* the async push's conflict handler runs under the KB lock ([566a044](https://github.com/BeppeTemp/cartographer/commit/566a044bf166213ec85c8b6d29b0da4bbd10ec3e)), closes [#2606](https://github.com/BeppeTemp/cartographer/issues/2606)
* the descent comment in settings.yaml says what projected does ([8db9745](https://github.com/BeppeTemp/cartographer/commit/8db97452d0c98e4b733678681d84a286b955bf39)), closes [#2707](https://github.com/BeppeTemp/cartographer/issues/2707)
* the ingest skill points to the binary-original and agent-kept-feed recipes ([443e765](https://github.com/BeppeTemp/cartographer/commit/443e765ec14cdbee49abc3ee51a2b1747a92d1ad)), closes [#2577](https://github.com/BeppeTemp/cartographer/issues/2577)


### General

#### Features

* a client plugin exports functions and calls its dependencies' with plugins.call ([dec8ee6](https://github.com/BeppeTemp/cartographer/commit/dec8ee6ccb5051af7dd0badf5d30e9719d8d2111))
* a server plugin pin takes kbs, allow_hosts, allow_private_hosts, allow_insecure_http and call_timeout (dormant) ([aa208ea](https://github.com/BeppeTemp/cartographer/commit/aa208eacd64605ed5896caabec9812c62bb210fe))
* a server script exports functions and calls its dependencies' on the same KB ([9dfe7b6](https://github.com/BeppeTemp/cartographer/commit/9dfe7b601aea8d1cb6cc053bcde1e9b3576a29c3))
* a server script's tool call runs under the pin's permissions, one at a time (dormant) ([cdb68bd](https://github.com/BeppeTemp/cartographer/commit/cdb68bd2c5b99b7b4247434d2f274c55c679db65))
* **api:** /kbs rows and /kb-map carry the contained KBs ([29c9d45](https://github.com/BeppeTemp/cartographer/commit/29c9d4535547b87b2d9b69c76a7ac3989045eb35)), closes [#2468](https://github.com/BeppeTemp/cartographer/issues/2468)
* **guide:** the operating guide points at kb_status relations ([8703ec6](https://github.com/BeppeTemp/cartographer/commit/8703ec60f96695c9dd5052711dbe151df0dba7fe))
* **guide:** the relations line also follows a declared contains ([405a9fe](https://github.com/BeppeTemp/cartographer/commit/405a9fe00434c3959bcadb3bbc5c7f79c1e8ccf9))
* Meridian offers the server scripts family ([6d294f9](https://github.com/BeppeTemp/cartographer/commit/6d294f98e8c1a7fab5f16fc2a494267718cd0af9))
* pluginserver.ScriptProgram.RunTool runs a tool under the effective permissions, the process-wide slot and the pin's call_timeout ([cdb68bd](https://github.com/BeppeTemp/cartographer/commit/cdb68bd2c5b99b7b4247434d2f274c55c679db65))
* server_depends is checked at call time against kb_status.plugins ([b2023e2](https://github.com/BeppeTemp/cartographer/commit/b2023e29cf571f407d4af7ec87ceb2f76f955b75))
* starcore accepts CallSpec.InsecureHTTP and server.star may name kb, which only works inside a call ([cdb68bd](https://github.com/BeppeTemp/cartographer/commit/cdb68bd2c5b99b7b4247434d2f274c55c679db65))
* the pin is judged against the manifest at start, env names are checked and vendor prints the pin ([aa208ea](https://github.com/BeppeTemp/cartographer/commit/aa208eacd64605ed5896caabec9812c62bb210fe))
* the plugins pin parses the five keys, refused as unknown while the family is off ([aa208ea](https://github.com/BeppeTemp/cartographer/commit/aa208eacd64605ed5896caabec9812c62bb210fe))

#### Bug Fixes

* a build without the server scripts family refuses operator_hosts with any value ([c7005c5](https://github.com/BeppeTemp/cartographer/commit/c7005c52047c1faf08f63ed744aae8f3088a1fd9))
* a modified vendored plugin names its remedy, plugin list shows the approved digest, a second serve says it waits for the audit log ([3349a19](https://github.com/BeppeTemp/cartographer/commit/3349a19958f0310e55c20d94c1efd8ed8f1ba709)), closes [#2716](https://github.com/BeppeTemp/cartographer/issues/2716)
* a script's Go-side builtins are bounded by the length or depth of their argument ([5244f87](https://github.com/BeppeTemp/cartographer/commit/5244f87a99bff361b39b943338cf69787a64f761))
* a Surveyor item that fails without a record starves the queue, and the unit list is not paged ([54920c2](https://github.com/BeppeTemp/cartographer/commit/54920c22b3684c688f0bd10bb495f1e4220e0f50)), closes [#2632](https://github.com/BeppeTemp/cartographer/issues/2632)
* a Surveyor leaves alone the Sources of a recipe it does not know ([cd55bf2](https://github.com/BeppeTemp/cartographer/commit/cd55bf22f37bcaf7c75aca22e5ab606a72d58b0d)), closes [#2722](https://github.com/BeppeTemp/cartographer/issues/2722)
* an ingest run writes only its unit's targets ([c60ebd7](https://github.com/BeppeTemp/cartographer/commit/c60ebd7023038c3f50d4a63aed4241d6c66be85f))
* call with no routed endpoint recorded names connect when no agent is connected ([a4d9273](https://github.com/BeppeTemp/cartographer/commit/a4d9273ff22c54990593fd029c95fcc16e7a7431)), closes [#2568](https://github.com/BeppeTemp/cartographer/issues/2568)
* **docs:** 0.32 upgrade notes, a Surveyor token example with its kind, the kb-relations row ([e97b045](https://github.com/BeppeTemp/cartographer/commit/e97b04569d142fe5c21ac64bf8d81ad806d3177f)), closes [#2690](https://github.com/BeppeTemp/cartographer/issues/2690)
* **docs:** a scenario for a central read-only server behind a web UI ([140d70f](https://github.com/BeppeTemp/cartographer/commit/140d70f7ad5a5c6081c71d113db35209ca0d500f)), closes [#2578](https://github.com/BeppeTemp/cartographer/issues/2578)
* **docs:** a written deprecation and support policy for the public contracts ([2b4d382](https://github.com/BeppeTemp/cartographer/commit/2b4d38270829553f90825138862c570522f8418d)), closes [#2579](https://github.com/BeppeTemp/cartographer/issues/2579)
* **docs:** align plugins, inheritance, API, upgrade notes and the guide cap with 0.32 ([58fcc3c](https://github.com/BeppeTemp/cartographer/commit/58fcc3cfdfa58e8a4aa0c41716b9afe2237e8f87)), closes [#2703](https://github.com/BeppeTemp/cartographer/issues/2703)
* **docs:** decision links, origin HEAD and three upgrade lines after the 0.32 fixes ([c438d7a](https://github.com/BeppeTemp/cartographer/commit/c438d7ac36d4f387cef1c345d4ef3cae08fb35bf)), closes [#2737](https://github.com/BeppeTemp/cartographer/issues/2737)
* **docs:** move the lint reference out of data-plane.md, which is at its line cap ([9cf830d](https://github.com/BeppeTemp/cartographer/commit/9cf830d34f4be60504fb35bcb999470a6b3807fd)), closes [#2575](https://github.com/BeppeTemp/cartographer/issues/2575)
* **docs:** number the server-scripts decision that a pull request merged unnumbered ([77e64d2](https://github.com/BeppeTemp/cartographer/commit/77e64d2d824e045389290c7740a1fe2828d9f9df))
* **docs:** the paths.yaml row of control-plane.md names the placeholder key grammar ([f9aa900](https://github.com/BeppeTemp/cartographer/commit/f9aa900fdd4d015e0a0f898299b60c726dac7f14)), closes [#2570](https://github.com/BeppeTemp/cartographer/issues/2570)
* hierarchy messages name the step that applies ([910840e](https://github.com/BeppeTemp/cartographer/commit/910840e94902604ca25031e989abe2547651c308)), closes [#2726](https://github.com/BeppeTemp/cartographer/issues/2726)
* map_list answers an empty list, not null or prose ([adef5dc](https://github.com/BeppeTemp/cartographer/commit/adef5dcd7710e33cd1a2d33fd1a66c74d79e3e16)), closes [#2569](https://github.com/BeppeTemp/cartographer/issues/2569)
* plugin vendor and validate print remote text unescaped, a glob rebuilds its deny set per file, three strict YAML decoders ([28ccebe](https://github.com/BeppeTemp/cartographer/commit/28ccebe7e70ebe64668c156cbcd36218bfd43477)), closes [#2635](https://github.com/BeppeTemp/cartographer/issues/2635)
* plugin vendor no longer panics on a plugin with depends whose dependency is not checked ([9dfe7b6](https://github.com/BeppeTemp/cartographer/commit/9dfe7b601aea8d1cb6cc053bcde1e9b3576a29c3))
* small consistency fixes in auth, sops and mcpexec ([50bbf04](https://github.com/BeppeTemp/cartographer/commit/50bbf04a6a5a76a306365edf5277bde8ad2839a8)), closes [#2625](https://github.com/BeppeTemp/cartographer/issues/2625)
* stricter logo, credential-path and redirect rules for plugins ([8e19455](https://github.com/BeppeTemp/cartographer/commit/8e19455af0680a23c62df95f13d5a1445603de09))
* the doctor's archive instruction prescribes a link that resolves ([570650d](https://github.com/BeppeTemp/cartographer/commit/570650d84b5bc623e75ca794114d8d4530848018)), closes [#2718](https://github.com/BeppeTemp/cartographer/issues/2718)
* the doctor's log says why an item was refused, left or failed, and when a run has nothing to do ([d2aaa80](https://github.com/BeppeTemp/cartographer/commit/d2aaa80b84c3ec851e060230572a4ed4cba43d8b)), closes [#2719](https://github.com/BeppeTemp/cartographer/issues/2719)
* the prometheus-verdicts example asks only for writes the ingest guard admits ([0615ac8](https://github.com/BeppeTemp/cartographer/commit/0615ac8da7306f771509dc9faf949a2397b09322)), closes [#2721](https://github.com/BeppeTemp/cartographer/issues/2721)
* the Surveyor heartbeat drops its runs post past 16 alarms, and a connector failure leaves its child running ([263f2e4](https://github.com/BeppeTemp/cartographer/commit/263f2e413af1b63c2c532eb23248ffe856c5255e)), closes [#2634](https://github.com/BeppeTemp/cartographer/issues/2634)
* the Surveyor spends model tokens again on examined candidates, outages and volatile pages ([85a0805](https://github.com/BeppeTemp/cartographer/commit/85a0805fe0ec57d8afe689c455c43759edd07a1d)), closes [#2633](https://github.com/BeppeTemp/cartographer/issues/2633)
* whoami lists an identical permission rule once ([ddf77f7](https://github.com/BeppeTemp/cartographer/commit/ddf77f706d0dcc6b9ad4e3cd6aa861b0afd7f40a)), closes [#2567](https://github.com/BeppeTemp/cartographer/issues/2567)


### Performance Improvements

* **kb:** every search reloads all index hashes and rebuilds the link graph ([c2f8022](https://github.com/BeppeTemp/cartographer/commit/c2f8022d993f06832b0f386155f26dbb3e15c692)), closes [#2644](https://github.com/BeppeTemp/cartographer/issues/2644)

## [0.31.0](https://github.com/BeppeTemp/cartographer/compare/v0.30.1...v0.31.0) (2026-12-04)


### Atlas

#### Features

* show the image assets a concept embeds ([#2506](https://github.com/BeppeTemp/cartographer/issues/2506)) ([2d30701](https://github.com/BeppeTemp/cartographer/commit/2d30701880ccbf96af20b1af2f913adec4c28ce3))

#### Bug Fixes

* leave API reads out of the audit block by default ([b9f279c](https://github.com/BeppeTemp/cartographer/commit/b9f279c6e1f6529b88b3ae514e364231d53839f7)), closes [#2527](https://github.com/BeppeTemp/cartographer/issues/2527)


### MCP tools

#### Bug Fixes

* a proxy request names its user, or is refused ([7c4cb79](https://github.com/BeppeTemp/cartographer/commit/7c4cb79b57c53ad0a5c0e707a52d9039efead620))
* a skill that does not load is named by its KB path, with the remedy ([ba15cb4](https://github.com/BeppeTemp/cartographer/commit/ba15cb426e43e1368af2ba7845e3ae3492f3eae4)), closes [#2541](https://github.com/BeppeTemp/cartographer/issues/2541)
* a stale if_match answers stale_write before any edit is matched ([f1c793c](https://github.com/BeppeTemp/cartographer/commit/f1c793c2960ae01e2dfcd2bea19a47d4a0d193d3)), closes [#2532](https://github.com/BeppeTemp/cartographer/issues/2532)
* an id invalid in its Map segment answers with the id's error under index_entry ([be642c9](https://github.com/BeppeTemp/cartographer/commit/be642c96f6efb5e397a80e112881a41668763203)), closes [#2545](https://github.com/BeppeTemp/cartographer/issues/2545)
* artifact_move and kb_repair name the control character and the right remedy ([0e5bf9b](https://github.com/BeppeTemp/cartographer/commit/0e5bf9bb9a2e2c80cba18e25cb19102c57dfb6c0)), closes [#2544](https://github.com/BeppeTemp/cartographer/issues/2544)
* artifact_write refuses a colon in an artifact path ([f66b19a](https://github.com/BeppeTemp/cartographer/commit/f66b19a7734d39f78a5151d4a9dbb70b1e071755)), closes [#2499](https://github.com/BeppeTemp/cartographer/issues/2499)
* record HTTP API reads ([875bccb](https://github.com/BeppeTemp/cartographer/commit/875bccbe2e625d61fd02c2ab438cbf2e1792e8b4))
* refuse a backslash in an artifact path and name the control character ([17f4393](https://github.com/BeppeTemp/cartographer/commit/17f43934d28a994ecd69ab76d61d7d7e0fd68661)), closes [#2539](https://github.com/BeppeTemp/cartographer/issues/2539)
* refuse the characters Windows forbids in an artifact file name ([bbecd46](https://github.com/BeppeTemp/cartographer/commit/bbecd46c3f4888f79a173921cc11a6aa71908525)), closes [#2530](https://github.com/BeppeTemp/cartographer/issues/2530)
* say how to start an ingest, what the templates are, how to retire a page ([443a8a5](https://github.com/BeppeTemp/cartographer/commit/443a8a595742d73b0cbda95592c763b65feb370a)), closes [#2534](https://github.com/BeppeTemp/cartographer/issues/2534)
* scope the secret cache per caller ([6f79ad8](https://github.com/BeppeTemp/cartographer/commit/6f79ad8bcd5a3b0b2248176daec1a933132b45d0))
* supersede drops the retired page's curated index entry ([43ea172](https://github.com/BeppeTemp/cartographer/commit/43ea1726d12651b8f2cdea5ec251ccc6b11dfbcc)), closes [#2512](https://github.com/BeppeTemp/cartographer/issues/2512)
* the artifact writers refuse a path Windows cannot hold, before it reaches the disk ([08b6beb](https://github.com/BeppeTemp/cartographer/commit/08b6bebb9d2996620f96dd92d291eeba3c44457e)), closes [#2498](https://github.com/BeppeTemp/cartographer/issues/2498)


### Client & CLI

#### Features

* warn on retired or Claude tool names in providers.antigravity.tools ([#2517](https://github.com/BeppeTemp/cartographer/issues/2517)) ([1c9c7a9](https://github.com/BeppeTemp/cartographer/commit/1c9c7a9a712017d7901356e87f491cde4573b06a))

#### Bug Fixes

* a refused file's remedy and a directory-twin suggestion name a way that works ([f5a772e](https://github.com/BeppeTemp/cartographer/commit/f5a772e78813720526a1deded99ba5d6c6697511)), closes [#2550](https://github.com/BeppeTemp/cartographer/issues/2550)
* CLI wording: resolve -h, what paths set stores, the unknown signing key error, wait_undated and the audit flags ([60f2da9](https://github.com/BeppeTemp/cartographer/commit/60f2da9c589e6bb0b2227bcbc812a06855aee23b)), closes [#2497](https://github.com/BeppeTemp/cartographer/issues/2497)
* log "restarting" only when the tray exits for a relaunch ([3ad7dec](https://github.com/BeppeTemp/cartographer/commit/3ad7dec32b8c005688520f19f74ba7c6f854c466)), closes [#2529](https://github.com/BeppeTemp/cartographer/issues/2529)
* paths list says why a key outside the grammar is unresolved ([418f99b](https://github.com/BeppeTemp/cartographer/commit/418f99b06c7fa42e78a9960e7af9e2b346e4cc44)), closes [#2504](https://github.com/BeppeTemp/cartographer/issues/2504)
* report a moved secret target in the re-approval preview ([112dd80](https://github.com/BeppeTemp/cartographer/commit/112dd808cf4b1c10559ab12e6d6a5bf3e533b8c4)), closes [#2502](https://github.com/BeppeTemp/cartographer/issues/2502)
* resolve tells an invalid key to be renamed in the KB ([135ee45](https://github.com/BeppeTemp/cartographer/commit/135ee455609de4ae1df888d156dd6cc6952827c4)), closes [#2505](https://github.com/BeppeTemp/cartographer/issues/2505)
* restart the tray after its executable is replaced ([5902b9f](https://github.com/BeppeTemp/cartographer/commit/5902b9fc03da1fbfee93b6ad22907e19451ffdd9)), closes [#2518](https://github.com/BeppeTemp/cartographer/issues/2518)
* say why mcp exec needs the whole KB ([950d826](https://github.com/BeppeTemp/cartographer/commit/950d8264b191df3d06f2b38dc664ed3b78ef54f6)), closes [#2503](https://github.com/BeppeTemp/cartographer/issues/2503)
* skip only the artifact whose file path is refused ([bf1da9b](https://github.com/BeppeTemp/cartographer/commit/bf1da9be5c4c9560e7f21c31d17705a82b905740)), closes [#2531](https://github.com/BeppeTemp/cartographer/issues/2531)
* status names an artifact the client refuses instead of reporting drift ([4d74692](https://github.com/BeppeTemp/cartographer/commit/4d746923873f7766f156cf9a66b00899cde4e5a1)), closes [#2540](https://github.com/BeppeTemp/cartographer/issues/2540)
* the tray keeps checking its executable after the launch path is gone ([352b59f](https://github.com/BeppeTemp/cartographer/commit/352b59f12b62ed7bcb36cc2c0a14652008253b76)), closes [#2528](https://github.com/BeppeTemp/cartographer/issues/2528)


### Server & KB

#### Features

* cartographer-kb-correct and cartographer-kb-answer, two new bundled skills ([d824bd9](https://github.com/BeppeTemp/cartographer/commit/d824bd93f483fa5b2e47b827ade8201c4f90cc12))
* the ancestors of a KB in order of distance, for one caller ([137c0fa](https://github.com/BeppeTemp/cartographer/commit/137c0faa345689fe9b6e417f77566aec78f360be))

#### Bug Fixes

* do not suggest an id the write refuses for a case-twin directory ([bbe78ff](https://github.com/BeppeTemp/cartographer/commit/bbe78ffd3f849d5b1286bb6ccb7e7066873dfd9a)), closes [#2553](https://github.com/BeppeTemp/cartographer/issues/2553)


### General

#### Bug Fixes

* **docs:** a refused file's remedy is artifact_delete or git, not artifact_move ([bd3e9b9](https://github.com/BeppeTemp/cartographer/commit/bd3e9b92ac9797afe6ea3d41f4f4387d30292f27))
* **docs:** list every spelling artifact_write refuses in data-plane.md ([2fcf81e](https://github.com/BeppeTemp/cartographer/commit/2fcf81ef824632c62ced8445b03c1b311969b8eb)), closes [#2536](https://github.com/BeppeTemp/cartographer/issues/2536)
* **docs:** statements the 0.31 changes made stale ([47a60a0](https://github.com/BeppeTemp/cartographer/commit/47a60a00af3a5d5cf6ede0c18142edd95aa29e7f)), closes [#2522](https://github.com/BeppeTemp/cartographer/issues/2522)
* **docs:** the index_entry id check and the Windows backslash remedy ([1154cba](https://github.com/BeppeTemp/cartographer/commit/1154cbab96af13f9d7eb00ebd9d3f3cc61dbd276))
* give the plugin-hooks example hooks the maximum timeout ([05cd94a](https://github.com/BeppeTemp/cartographer/commit/05cd94a8b9a3ee1eb3f7b861c6b1bcd426cb16ec)), closes [#2509](https://github.com/BeppeTemp/cartographer/issues/2509) [#2515](https://github.com/BeppeTemp/cartographer/issues/2515)
* refuse a role rule that names both maps and journals ([cd05eaf](https://github.com/BeppeTemp/cartographer/commit/cd05eafb8135134852c6e526e6595cdf5553e065)), closes [#2508](https://github.com/BeppeTemp/cartographer/issues/2508)

## [0.30.1](https://github.com/BeppeTemp/cartographer/compare/v0.30.0...v0.30.1) (2026-12-02)


### MCP tools

#### Bug Fixes

* an MCP approval binds where its secret references point ([c2d70f9](https://github.com/BeppeTemp/cartographer/commit/c2d70f9751a10b998cae0554c1fc2d73553d6dfd))


### Lint & repair

#### Bug Fixes

* read review_after with one parser, date or RFC 3339 ([752a5f0](https://github.com/BeppeTemp/cartographer/commit/752a5f085e21d7019c92b0dd1f7f60ce4d66225d)), closes [#2485](https://github.com/BeppeTemp/cartographer/issues/2485)


### Client & CLI

#### Bug Fixes

* a placeholder key outside the grammar is not resolution drift ([ff57258](https://github.com/BeppeTemp/cartographer/commit/ff5725837d5cb4092b50a63b41890d48e6ab1b51)), closes [#2496](https://github.com/BeppeTemp/cartographer/issues/2496)
* a prune removes the empty own directory of a pruned skill or agent ([4d393c7](https://github.com/BeppeTemp/cartographer/commit/4d393c77bbc84f91e07554a694872e6b5d3c3151)), closes [#2480](https://github.com/BeppeTemp/cartographer/issues/2480)
* paths.yaml accepts every placeholder key, and resolve honours the declared default ([c7e1a6e](https://github.com/BeppeTemp/cartographer/commit/c7e1a6e40c9fd8b71c4d4141b21bd3edc9c9f05d)), closes [#2484](https://github.com/BeppeTemp/cartographer/issues/2484)
* placeholder keys: a cited-only key outside the grammar is never resolved, and two messages quote keys ([f262386](https://github.com/BeppeTemp/cartographer/commit/f262386ebfa93a81d59d71e26c55afea09c8e37e)), closes [#2490](https://github.com/BeppeTemp/cartographer/issues/2490)
* record the stable Homebrew path in the service on Linuxbrew ([54051da](https://github.com/BeppeTemp/cartographer/commit/54051dac34fe8a1938659e25cd38aab155e031cc)), closes [#2486](https://github.com/BeppeTemp/cartographer/issues/2486)


### Server & KB

#### Bug Fixes

* read a missing resolution_status as open in every reader ([59e59f4](https://github.com/BeppeTemp/cartographer/commit/59e59f4651b3414075af4a102bf800d2431da033)), closes [#2483](https://github.com/BeppeTemp/cartographer/issues/2483)
* sync rewrites the provenance footer of a renamed KB ([#2482](https://github.com/BeppeTemp/cartographer/issues/2482)) ([7f78f04](https://github.com/BeppeTemp/cartographer/commit/7f78f0450ea5162c917ed09bdaeca044a49a3a66)), closes [#2479](https://github.com/BeppeTemp/cartographer/issues/2479)


### General

#### Bug Fixes

* **docs:** placeholder grammar, secret-bound approvals and 0.30.1 upgrade notes drift ([fed4c8f](https://github.com/BeppeTemp/cartographer/commit/fed4c8f935ff0a91e0c889386257be8a370be56c)), closes [#2495](https://github.com/BeppeTemp/cartographer/issues/2495)
* state that a changed recorded source also triggers a rewrite in ComputeDiff ([6b983a6](https://github.com/BeppeTemp/cartographer/commit/6b983a6ee5865634bfe510b6551d0debe2c510ea)), closes [#2488](https://github.com/BeppeTemp/cartographer/issues/2488)

## [0.30.0](https://github.com/BeppeTemp/cartographer/compare/v0.29.2...v0.30.0) (2026-11-30)


### Atlas

#### Features

* a dashboard selector in the Work page ([703bdd5](https://github.com/BeppeTemp/cartographer/commit/703bdd5ca236e33f9d80c7e25d3c6a61671334a6))
* a longest-common-subsequence line diff with folded context, tested ([0d64a7c](https://github.com/BeppeTemp/cartographer/commit/0d64a7ce70801a430e53c4e913aabe3066fd51c2))
* a minimal KB map panel ([a37ef00](https://github.com/BeppeTemp/cartographer/commit/a37ef008fac6eb86d55c62b151e2785ad62d6391))
* a persistent run trend on the Surveyor tab ([9d2df28](https://github.com/BeppeTemp/cartographer/commit/9d2df2808df4fc17b1940b9d826c29d0e6a5e834))
* ActivityCharts, the figure tiles, the When strip and the filter chips ([0d64a7c](https://github.com/BeppeTemp/cartographer/commit/0d64a7ce70801a430e53c4e913aabe3066fd51c2))
* ConceptDiff, folded files with hunks, whole-file view and disabled actions ([2bca5c1](https://github.com/BeppeTemp/cartographer/commit/2bca5c119f0e09dd36127cba2ed958e069e5b9a3))
* draw cross-KB links and external edges ([686e62b](https://github.com/BeppeTemp/cartographer/commit/686e62ba9901d4900f06b4c8db29d76789c82338))
* draw the agenda widget in DashboardView ([0d70876](https://github.com/BeppeTemp/cartographer/commit/0d70876d98b96acbc3ecbfaa138f4e5136784127))
* fetchDashboards and fetchDashboard with the resolved shapes ([703bdd5](https://github.com/BeppeTemp/cartographer/commit/703bdd5ca236e33f9d80c7e25d3c6a61671334a6))
* fetchDiff and the ConceptDiff wire types ([2bca5c1](https://github.com/BeppeTemp/cartographer/commit/2bca5c119f0e09dd36127cba2ed958e069e5b9a3))
* fetchSurveyorHistory and its types ([9d2df28](https://github.com/BeppeTemp/cartographer/commit/9d2df2808df4fc17b1940b9d826c29d0e6a5e834)), closes [#2078](https://github.com/BeppeTemp/cartographer/issues/2078)
* kanban and list dashboard widgets ([1dc88d8](https://github.com/BeppeTemp/cartographer/commit/1dc88d8160b8fe2125fc7a24e5164d95b1297c87))
* link a Surveyor run to its commits by run id ([6f5f050](https://github.com/BeppeTemp/cartographer/commit/6f5f0503235f1a37c1864bd27eb5f6dc656451dc))
* links dashboard widget drawn ([bce17b6](https://github.com/BeppeTemp/cartographer/commit/bce17b6c4d76591d0c27a53c5cc4cbcf67ee6362))
* reword the note under the runs list and give the demo KBs Surveyor-Run trailers, one commit without ([6f5f050](https://github.com/BeppeTemp/cartographer/commit/6f5f0503235f1a37c1864bd27eb5f6dc656451dc))
* SurveyorActivity, runs grouped by day with their pages beneath ([d08721c](https://github.com/BeppeTemp/cartographer/commit/d08721c79958d4025996634e079856139045c429))
* table and timeline dashboard widgets drawn ([060600f](https://github.com/BeppeTemp/cartographer/commit/060600fc7e10be3e45bfbd49470a7ba57ec5025b))
* the Activity chart components and the line diff, not yet wired ([0d64a7c](https://github.com/BeppeTemp/cartographer/commit/0d64a7ce70801a430e53c4e913aabe3066fd51c2))
* the Activity hero, filters and timeline of the Users tab ([10b89a8](https://github.com/BeppeTemp/cartographer/commit/10b89a86f92d0600c05a5824e9f4e826f90b1a04))
* the Activity page redesigned: Users and Surveyor tabs, a row opens its diff in place ([10b89a8](https://github.com/BeppeTemp/cartographer/commit/10b89a86f92d0600c05a5824e9f4e826f90b1a04))
* the agenda dashboard widget ([0d70876](https://github.com/BeppeTemp/cartographer/commit/0d70876d98b96acbc3ecbfaa138f4e5136784127))
* the concept diff view, not yet wired ([2bca5c1](https://github.com/BeppeTemp/cartographer/commit/2bca5c119f0e09dd36127cba2ed958e069e5b9a3))
* the concept's Links tab lists the cross-KB edges under "Other KBs": resolved rows are links, missing rows are styled as broken, every other state is one muted text with one tooltip, whatever the cause ([686e62b](https://github.com/BeppeTemp/cartographer/commit/686e62ba9901d4900f06b4c8db29d76789c82338))
* the dashboard grid with stat and note widgets ([5a74acf](https://github.com/BeppeTemp/cartographer/commit/5a74acfbcf0bee96e5f72507380339fbd38633ff))
* the icon and accent lists mirrored from the Go side, with a test that fails on drift ([5a74acf](https://github.com/BeppeTemp/cartographer/commit/5a74acfbcf0bee96e5f72507380339fbd38633ff))
* the links widget draws the KB name beside the title and neutral text for the other states ([2fd2f73](https://github.com/BeppeTemp/cartographer/commit/2fd2f73bb6340bffb98940fd654452946010dfb1))
* the page graph draws a resolved external edge as a small stub node labelled with the id, read from graph/external beside the graph (never from the cached graph) and kept per KB and Map ([686e62b](https://github.com/BeppeTemp/cartographer/commit/686e62ba9901d4900f06b4c8db29d76789c82338))
* the Segmented control takes a className ([d08721c](https://github.com/BeppeTemp/cartographer/commit/d08721c79958d4025996634e079856139045c429))
* the Surveyor's runs by day with the pages each wrote, not yet wired ([d08721c](https://github.com/BeppeTemp/cartographer/commit/d08721c79958d4025996634e079856139045c429))

#### Bug Fixes

* a review date is due the day after it, as lint reads it ([1dc88d8](https://github.com/BeppeTemp/cartographer/commit/1dc88d8160b8fe2125fc7a24e5164d95b1297c87))
* the Activity row of a page created and edited in the window carries the added badge ([8f1d20d](https://github.com/BeppeTemp/cartographer/commit/8f1d20dad2838c33d07d567b0cb7b4eb679fbf38)), closes [#2448](https://github.com/BeppeTemp/cartographer/issues/2448)
* the KB map draws hierarchies, standalone KBs and each KB's week ([a0be367](https://github.com/BeppeTemp/cartographer/commit/a0be36750b27e6a58b9a4fa950f122d822815433))
* the Surveyor tab tests hold the clock at midday ([5ab32bf](https://github.com/BeppeTemp/cartographer/commit/5ab32bf921b60018285230f5dc6964a1ba46ec18)), closes [#2396](https://github.com/BeppeTemp/cartographer/issues/2396)


### MCP tools

#### Features

* a delete refuses while a KB the caller writes links the page; force lifts it ([bf047fa](https://github.com/BeppeTemp/cartographer/commit/bf047fa686818a5f5b5e0547ce33280b029fd23c))
* a KB's revision accounts for the linked KBs the caller reads whole ([ed48b8d](https://github.com/BeppeTemp/cartographer/commit/ed48b8db40659b3e0eccebf0524bdb1b45e6ca3d))
* a move rewrites the cross-KB links to the moved page ([964456a](https://github.com/BeppeTemp/cartographer/commit/964456ab375b23cd821e2637dec6f7dd3c463ed1))
* a persistent store of daily Surveyor run counters ([fa6629a](https://github.com/BeppeTemp/cartographer/commit/fa6629adb178c77d608b578ad1b7a08c48f9939b)), closes [#2078](https://github.com/BeppeTemp/cartographer/issues/2078)
* a preset may carry dashboards and no map contract ([80367bc](https://github.com/BeppeTemp/cartographer/commit/80367bcd18c0170a05df726b69f2848dc6a87151))
* a transfer retargets cross-KB links to the moved pages ([57ed168](https://github.com/BeppeTemp/cartographer/commit/57ed168463580011c44712fe4518e3cb2d0db016))
* agenda buckets (overdue first) within a horizon ([29c473a](https://github.com/BeppeTemp/cartographer/commit/29c473a510bc533c6779cf0e91890c749938f686))
* concept_batch delete operations take force ([bf047fa](https://github.com/BeppeTemp/cartographer/commit/bf047fa686818a5f5b5e0547ce33280b029fd23c))
* concept_delete and concept_batch refuse while a KB the caller writes links the page ([bf047fa](https://github.com/BeppeTemp/cartographer/commit/bf047fa686818a5f5b5e0547ce33280b029fd23c))
* concept_move and concept_archive retarget cross-KB links in the KBs the caller can write ([964456a](https://github.com/BeppeTemp/cartographer/commit/964456ab375b23cd821e2637dec6f7dd3c463ed1))
* count Surveyor runs persistently and serve them to the Atlas ([b799298](https://github.com/BeppeTemp/cartographer/commit/b7992986bf4340fdd0ffdbc2540b746a701c8cb1))
* cross_link_rewrite retargets the cross-KB links of one KB ([3eeb2cb](https://github.com/BeppeTemp/cartographer/commit/3eeb2cb77d66d6411308fd69758e6918b69f39ac))
* cross-KB edges and backlinks in graph_neighbors and the Atlas routes ([b89dae4](https://github.com/BeppeTemp/cartographer/commit/b89dae4c51b2f4f982801338022725b44b3a5a67))
* dashboard UI routes and live refresh on dashboard edits ([c3927dd](https://github.com/BeppeTemp/cartographer/commit/c3927dd900ddf77a0389da3a0fc8bd45614bd0ad))
* dashboard_list and dashboard_get ([7394032](https://github.com/BeppeTemp/cartographer/commit/739403218a4fd7913585d8496565cc0b7e6bcdbb))
* dashboard_patch and dashboard_delete ([c001182](https://github.com/BeppeTemp/cartographer/commit/c0011822aa45581bf82db67da2ab46f91a8b717c))
* GET /api/ui/v1/kbs/{kb}/diff returns a concept's text before and after a time span ([a05a05f](https://github.com/BeppeTemp/cartographer/commit/a05a05f420a71fbab2be96ac268f5d8fa3f40796))
* GET /api/ui/v1/kbs/{kb}/surveyor-history with query days (1..90, default 30), first_day of the queried KB and persisted ([b799298](https://github.com/BeppeTemp/cartographer/commit/b7992986bf4340fdd0ffdbc2540b746a701c8cb1)), closes [#2078](https://github.com/BeppeTemp/cartographer/issues/2078)
* GET /kbs/{kb}/dashboards and /kbs/{kb}/dashboards/{name} relay dashboard_list and dashboard_get with the caller's principal; the route table gains path variables beside {kb}, declared in the OpenAPI document ([c3927dd](https://github.com/BeppeTemp/cartographer/commit/c3927dd900ddf77a0389da3a0fc8bd45614bd0ad))
* graph_neighbors answers `cross` and `cross_count` for the requested page, omitted when empty ([b89dae4](https://github.com/BeppeTemp/cartographer/commit/b89dae4c51b2f4f982801338022725b44b3a5a67))
* group by status, map, type or field:&lt;key&gt;, with fixed kanban columns ([29c473a](https://github.com/BeppeTemp/cartographer/commit/29c473a510bc533c6779cf0e91890c749938f686))
* group, column, agenda and stat resolution of dashboard widgets ([29c473a](https://github.com/BeppeTemp/cartographer/commit/29c473a510bc533c6779cf0e91890c749938f686))
* links dashboard widget across KBs ([2fd2f73](https://github.com/BeppeTemp/cartographer/commit/2fd2f73bb6340bffb98940fd654452946010dfb1))
* links dashboard widget for the own KB ([a1682df](https://github.com/BeppeTemp/cartographer/commit/a1682dfdea4f68d876c454b37b1e15899831a64f))
* lint, kb_status and the Atlas overview append the relation findings after the cached run ([f3e2d15](https://github.com/BeppeTemp/cartographer/commit/f3e2d15b16d2e8f372d63331d7322658d446e06f))
* one neutral outcome for a cross-KB link a caller cannot read ([d247378](https://github.com/BeppeTemp/cartographer/commit/d247378c596ffb562aa32ded13296c75eb4b3fd7))
* per-file visibility and size caps on the diff route (a text is capped at 256 KiB, a concept at 100 revisions) ([a05a05f](https://github.com/BeppeTemp/cartographer/commit/a05a05f420a71fbab2be96ac268f5d8fa3f40796))
* preset_list exposes the dashboards of a preset as ready dashboard_patch ops ([6f3a366](https://github.com/BeppeTemp/cartographer/commit/6f3a36672520e143c795945af521bfe27e06a64c))
* PresetCreate.IsZero names a contract made of nothing ([80367bc](https://github.com/BeppeTemp/cartographer/commit/80367bcd18c0170a05df726b69f2848dc6a87151))
* relationNames and relationStamp join crossNamedKBs and uiWholeStamp ([dc28692](https://github.com/BeppeTemp/cartographer/commit/dc2869225ed1bbfa112677883ee2c1087ebfc497))
* resolve dashboard widgets against the KB ([171d56c](https://github.com/BeppeTemp/cartographer/commit/171d56ce4676f2c57d9f79cbfde313a10451185b))
* resolve links against the readable concepts and name them in the tool descriptions ([a1682df](https://github.com/BeppeTemp/cartographer/commit/a1682dfdea4f68d876c454b37b1e15899831a64f))
* resolve table and timeline widgets and name them in the tool descriptions ([3600e47](https://github.com/BeppeTemp/cartographer/commit/3600e4732784bab3ce9160a9f22e3225cc367b1a))
* resolveCrossLink asks crossStateFor and returns its state as is ([2fd2f73](https://github.com/BeppeTemp/cartographer/commit/2fd2f73bb6340bffb98940fd654452946010dfb1))
* stat with a count or per-group counts ([29c473a](https://github.com/BeppeTemp/cartographer/commit/29c473a510bc533c6779cf0e91890c749938f686))
* sync_pull carries a KB's relations ([6d7135e](https://github.com/BeppeTemp/cartographer/commit/6d7135e135235e41696ec7c843dac6c61b59013d))
* table and timeline dashboard widgets ([3600e47](https://github.com/BeppeTemp/cartographer/commit/3600e4732784bab3ce9160a9f22e3225cc367b1a))
* the Atlas KB list carries a KB's relations ([567246e](https://github.com/BeppeTemp/cartographer/commit/567246ea5d0e9dba67642c88cf3b95a0b8236cc2))
* the Atlas revision follows the KBs a KB is linked with ([ed48b8d](https://github.com/BeppeTemp/cartographer/commit/ed48b8db40659b3e0eccebf0524bdb1b45e6ca3d))
* the concept route answers `cross`, and GET /kbs/{kb}/graph/external lists the cross edges of the visible pages, never cached ([b89dae4](https://github.com/BeppeTemp/cartographer/commit/b89dae4c51b2f4f982801338022725b44b3a5a67))
* the KB map route with declared relations and cross-KB link counts ([f16965e](https://github.com/BeppeTemp/cartographer/commit/f16965e502fc47e28bfb1dd21624c68deae0996c))
* the overview cache key and stamp account for a KB's relations ([dc28692](https://github.com/BeppeTemp/cartographer/commit/dc2869225ed1bbfa112677883ee2c1087ebfc497))
* write the Surveyor run as a commit trailer and return it per concept ([2162e3a](https://github.com/BeppeTemp/cartographer/commit/2162e3a559f455649846e6dddc947d23e7c2ac4b))

#### Bug Fixes

* a write refused on a transversal KB names the transversal declaration ([bcfe422](https://github.com/BeppeTemp/cartographer/commit/bcfe422f993f6ba9576fcc41d0ccdf4c1a5d7589)), closes [#2426](https://github.com/BeppeTemp/cartographer/issues/2426)
* call --list against a silent server waits once for --timeout and ends on the error ([85ca055](https://github.com/BeppeTemp/cartographer/commit/85ca055d0a9411f41c126a9661db20006d236b15)), closes [#2464](https://github.com/BeppeTemp/cartographer/issues/2464)
* dashboard_patch refusals name the 1-based op and its widget ([2499346](https://github.com/BeppeTemp/cartographer/commit/249934654781deb4396e778aa8d6123f227bef4d)), closes [#2428](https://github.com/BeppeTemp/cartographer/issues/2428)
* link ids are canonical concept ids and secret-scanned ([a1682df](https://github.com/BeppeTemp/cartographer/commit/a1682dfdea4f68d876c454b37b1e15899831a64f))
* name a Surveyor by a trailer, not by the commit author ([6e23469](https://github.com/BeppeTemp/cartographer/commit/6e23469bba976a34ebd964c38adde75773f90502)), closes [#2376](https://github.com/BeppeTemp/cartographer/issues/2376)
* say why a Surveyor settings report is refused and skip dummy tokens ([942ff28](https://github.com/BeppeTemp/cartographer/commit/942ff28549a8834acbad4cea5cac8670fbf4cf66)), closes [#2382](https://github.com/BeppeTemp/cartographer/issues/2382)
* the KB map and the KB list say why a KB's relations are unavailable ([a7040e1](https://github.com/BeppeTemp/cartographer/commit/a7040e107c2d93727d6b714e12e878720274f46d)), closes [#2447](https://github.com/BeppeTemp/cartographer/issues/2447)
* three error messages say what is wrong: no scope on a KB, a slow server on --list, a remote path without owner and name ([55229b6](https://github.com/BeppeTemp/cartographer/commit/55229b64fb2a9a026860688d51225af77130f084)), closes [#2446](https://github.com/BeppeTemp/cartographer/issues/2446)


### Lint & repair

#### Features

* an incoming or outgoing resolved cross-KB edge clears orphan ([cec8131](https://github.com/BeppeTemp/cartographer/commit/cec8131f9cc823e11f633364e42b7728f0e693f1))
* broken_cross_kb_link and cross-KB edges count for orphan ([cec8131](https://github.com/BeppeTemp/cartographer/commit/cec8131f9cc823e11f633364e42b7728f0e693f1))
* broken_cross_kb_link finds a link to a page missing in a mounted KB or naming its own KB ([cec8131](https://github.com/BeppeTemp/cartographer/commit/cec8131f9cc823e11f633364e42b7728f0e693f1))
* kb_relation_unresolved and kb_relation_cycle registered, with the Health labels and the rebuilt bundle ([f3e2d15](https://github.com/BeppeTemp/cartographer/commit/f3e2d15b16d2e8f372d63331d7322658d446e06f))
* report an unresolved or cyclic dependency ([f3e2d15](https://github.com/BeppeTemp/cartographer/commit/f3e2d15b16d2e8f372d63331d7322658d446e06f))

#### Bug Fixes

* legacy_tool_name never flags mcp__&lt;server&gt;__&lt;tool&gt; names ([30035f5](https://github.com/BeppeTemp/cartographer/commit/30035f511aa0c2c3bf21404985c244cad8d47695)), closes [#2458](https://github.com/BeppeTemp/cartographer/issues/2458)
* remote_path_prefixes keeps machine_path off a remote host's canonical paths ([b76a391](https://github.com/BeppeTemp/cartographer/commit/b76a3913a91dd8142f0cb6ea506ed9d4e95c58be)), closes [#2392](https://github.com/BeppeTemp/cartographer/issues/2392)
* skip a satellite whose added title words are its id segment ([88e5a53](https://github.com/BeppeTemp/cartographer/commit/88e5a533e5f345d6e67417a251cf8d052c88b374)), closes [#2354](https://github.com/BeppeTemp/cartographer/issues/2354)


### Client & CLI

#### Features

* `connect --kb` and `client bind` take --no-lineage and --exclude, with the usage errors of `workspace bind`; `client show`/`list` print the options and the lineage KBs with their seed ([03d9881](https://github.com/BeppeTemp/cartographer/commit/03d98815d75e03199bbf1a34b8e0fabbbd35eb94))
* `last change` line and `last_change` key in the status JSON ([fae3a22](https://github.com/BeppeTemp/cartographer/commit/fae3a22e358da4d6c461b7c9675af61513fafd7c))
* `workspace bind` takes --no-lineage and --exclude, with usage errors and a bind line that says what lineage adds ([3376c23](https://github.com/BeppeTemp/cartographer/commit/3376c23a1df1bc25f4ea09557be0bec08d76e509))
* `workspace list` and `workspace resolve` name each lineage KB with its seed and the opt-out command ([3376c23](https://github.com/BeppeTemp/cartographer/commit/3376c23a1df1bc25f4ea09557be0bec08d76e509))
* a KB can be declared transversal in the client config ([ce7b187](https://github.com/BeppeTemp/cartographer/commit/ce7b18732c3eaf7e662f00427136773d4a74aa5c))
* a provider bound to a KB receives the KBs it depends on ([aee5729](https://github.com/BeppeTemp/cartographer/commit/aee5729e209b89b47aaf1753f73c6ef5ca18941a))
* a provider can be bound to every KB the server mounts with kbs: all ([f18d146](https://github.com/BeppeTemp/cartographer/commit/f18d1460c8da34d49dd42500a2feaf33371c590a))
* a prune removes a provider root it created and left empty ([f439a2b](https://github.com/BeppeTemp/cartographer/commit/f439a2bf987cc8cfa1889d5e250759a3e56190fc)), closes [#2199](https://github.com/BeppeTemp/cartographer/issues/2199)
* a sync follows the server for a provider bound to all and acts only on a real answer ([38509a0](https://github.com/BeppeTemp/cartographer/commit/38509a030d1e6010fce2b16ff6fbdb9758f3883f))
* a transversal KB in skipped_kbs is held through heldKBs, in sync and in status ([c3d05b5](https://github.com/BeppeTemp/cartographer/commit/c3d05b528b65043324bcc2795dbb501b68cab390))
* a transversal KB is read-only in every session of a workspace-scope provider ([21e34e4](https://github.com/BeppeTemp/cartographer/commit/21e34e44be4f5472dcf3acf5591863a89e13a69f))
* a transversal KB's instructions reach the user-level block, in each client's file ([9596407](https://github.com/BeppeTemp/cartographer/commit/95964073e788ae54c95ab909ed3f58e4cfeefd5a))
* a workspace binding carries the KBs its KBs depend on ([e149167](https://github.com/BeppeTemp/cartographer/commit/e149167b8f688a49e98c8361a6e74f221e637561))
* bound folders, unbound folders, explicit provider bindings and roots scopes carry the transversal set; --no-kb and an erroring binding stay empty ([21e34e4](https://github.com/BeppeTemp/cartographer/commit/21e34e44be4f5472dcf3acf5591863a89e13a69f))
* bundle-only projection KBs, forProjection and the prefetch union carry the transversal KBs ([c3d05b5](https://github.com/BeppeTemp/cartographer/commit/c3d05b528b65043324bcc2795dbb501b68cab390))
* client bind &lt;provider&gt; --all records the marker without the network, and client list, show, reset and status name the origin all ([04201f7](https://github.com/BeppeTemp/cartographer/commit/04201f7e1b32ce2b25ffb316ce8ecdbb15e39170))
* connect --kb all records the all binding instead of the mounted names ([04201f7](https://github.com/BeppeTemp/cartographer/commit/04201f7e1b32ce2b25ffb316ce8ecdbb15e39170))
* doctor check `lineage` ([fae3a22](https://github.com/BeppeTemp/cartographer/commit/fae3a22e358da4d6c461b7c9675af61513fafd7c))
* every provider root a prune removes is announced, and listed in a dry run ([8e9e120](https://github.com/BeppeTemp/cartographer/commit/8e9e120de44ae481222880128111e6e71566e7ba)), closes [#2199](https://github.com/BeppeTemp/cartographer/issues/2199)
* knowledge_bases.&lt;kb&gt;.transversal and client kb --transversal ([ce7b187](https://github.com/BeppeTemp/cartographer/commit/ce7b18732c3eaf7e662f00427136773d4a74aa5c))
* opt out of lineage with connect and client bind ([03d9881](https://github.com/BeppeTemp/cartographer/commit/03d98815d75e03199bbf1a34b8e0fabbbd35eb94))
* opt out of lineage with workspace bind and see it in workspace list and resolve ([3376c23](https://github.com/BeppeTemp/cartographer/commit/3376c23a1df1bc25f4ea09557be0bec08d76e509))
* SetServerCA and a host-scoped transport in client.HTTPClient, shared with mcpprobe.Dial ([1dba4d0](https://github.com/BeppeTemp/cartographer/commit/1dba4d0c94c4cf7ef9046220cb25466d2fc15443))
* status and doctor report the lineage, its unresolved relations and the last change ([fae3a22](https://github.com/BeppeTemp/cartographer/commit/fae3a22e358da4d6c461b7c9675af61513fafd7c))
* sync and status say which KBs the server's list added or removed ([ed89d13](https://github.com/BeppeTemp/cartographer/commit/ed89d13883c2fb1abd0ac1e07bf9d0112c32e8d0))
* sync applies the lineage in the same run and announces what it widened ([f47b412](https://github.com/BeppeTemp/cartographer/commit/f47b4124cfe97655e024c9a8a7f8c1f0c4fc8bf9))
* sync prints the bindings it derived and the KBs brought by lineage, and a closing sum ([f47b412](https://github.com/BeppeTemp/cartographer/commit/f47b4124cfe97655e024c9a8a7f8c1f0c4fc8bf9))
* sync reads the relations of every bound KB and stores the lineage ([c9a99ea](https://github.com/BeppeTemp/cartographer/commit/c9a99ea6d1c496f1e30cfb639f2e46e29d69e558))
* the bundle-only projection carries a transversal KB's instructions, pulled once, held when the server cannot mount it ([c3d05b5](https://github.com/BeppeTemp/cartographer/commit/c3d05b528b65043324bcc2795dbb501b68cab390))
* the bundle-only projection rewrites every KB instructions artifact without its skills line, after verification ([9596407](https://github.com/BeppeTemp/cartographer/commit/95964073e788ae54c95ab909ed3f58e4cfeefd5a))
* the created-files ledger records directories ([a87058d](https://github.com/BeppeTemp/cartographer/commit/a87058dfd34fe4f55263a48506acd1198146de3b)), closes [#2199](https://github.com/BeppeTemp/cartographer/issues/2199)
* the creators of a provider root record it in the ledger ([bb5b420](https://github.com/BeppeTemp/cartographer/commit/bb5b4206f0977110c5dbc0e7f41594ea84494373)), closes [#2199](https://github.com/BeppeTemp/cartographer/issues/2199)
* the doctor pull set and approve include the transversal KBs ([9596407](https://github.com/BeppeTemp/cartographer/commit/95964073e788ae54c95ab909ed3f58e4cfeefd5a))
* the home-directory bind warning and client kb name the flag and where it has no effect ([ce7b187](https://github.com/BeppeTemp/cartographer/commit/ce7b18732c3eaf7e662f00427136773d4a74aa5c))
* the Surveyor sends its run id with each write ([549848d](https://github.com/BeppeTemp/cartographer/commit/549848d806555f2673d5334143232630b659a9ae))
* trust a private CA for the server with server.ca_file ([1dba4d0](https://github.com/BeppeTemp/cartographer/commit/1dba4d0c94c4cf7ef9046220cb25466d2fc15443))
* workspace resolve prints the added KBs apart from the folder's own ([21e34e4](https://github.com/BeppeTemp/cartographer/commit/21e34e44be4f5472dcf3acf5591863a89e13a69f))

#### Bug Fixes

* --exclude names a mounted KB, and status drops a lineage KB no longer bound ([1225fec](https://github.com/BeppeTemp/cartographer/commit/1225fecba4d32d7fb38153fad14529f01c766dd7)), closes [#2430](https://github.com/BeppeTemp/cartographer/issues/2430)
* `client bind` and Config.Bind refuse a KB the provider excludes ([03d9881](https://github.com/BeppeTemp/cartographer/commit/03d98815d75e03199bbf1a34b8e0fabbbd35eb94))
* a collision involving a lineage KB names its origin and the opt-out ([508b2d8](https://github.com/BeppeTemp/cartographer/commit/508b2d8bd89e226c3a4e255120ffca936cca2d46))
* a deadline after the request was sent names the server as slow ([1fe8e6f](https://github.com/BeppeTemp/cartographer/commit/1fe8e6fbf581d19628ccffc23c40c3a894bc31b7)), closes [#2416](https://github.com/BeppeTemp/cartographer/issues/2416)
* a KB the server could not mount is held with its files, region and entry, not pruned ([56ce42d](https://github.com/BeppeTemp/cartographer/commit/56ce42d2a1c0cb80e1e2300597df38c2a5ec92a2))
* a lineage KB never edits a tracked instructions file ([508b2d8](https://github.com/BeppeTemp/cartographer/commit/508b2d8bd89e226c3a4e255120ffca936cca2d46))
* a lone MCP marker line Codex leaves in config.toml is repaired, not refused ([c10bdc5](https://github.com/BeppeTemp/cartographer/commit/c10bdc567814fc625383d047096c1befb30eab93)), closes [#2453](https://github.com/BeppeTemp/cartographer/issues/2453)
* a machine file without a client config survives connect and the opt-out commands ([507edba](https://github.com/BeppeTemp/cartographer/commit/507edbaf724aaddccfed524596217279229b9941)), closes [#2348](https://github.com/BeppeTemp/cartographer/issues/2348)
* a server that accepted and never answers is named slow on every path ([e42fcbc](https://github.com/BeppeTemp/cartographer/commit/e42fcbc7b014ee20dc59337c519fa6d92c5e6506)), closes [#2425](https://github.com/BeppeTemp/cartographer/issues/2425)
* a shared instructions file keeps no cli sentence of an unrestricted sharer, and a failed merge warns ([3b462c2](https://github.com/BeppeTemp/cartographer/commit/3b462c2785016d489a2be366e4d80e5d558f5c36)), closes [#2452](https://github.com/BeppeTemp/cartographer/issues/2452) [#2449](https://github.com/BeppeTemp/cartographer/issues/2449)
* an https URL answered by a plain-HTTP server is not "unreachable" ([f43f8ec](https://github.com/BeppeTemp/cartographer/commit/f43f8ec7a778d38e56472f9d830bb69dc931e262)), closes [#2463](https://github.com/BeppeTemp/cartographer/issues/2463)
* approve judges the KBs sync will pull and says what to do for an unbound unsynced one ([52acfa7](https://github.com/BeppeTemp/cartographer/commit/52acfa78e4096004625d747b66f656c93a1b224c)), closes [#2347](https://github.com/BeppeTemp/cartographer/issues/2347) [#2349](https://github.com/BeppeTemp/cartographer/issues/2349)
* call cartographer from the Windows bootstrap and write-findings scripts ([dadf441](https://github.com/BeppeTemp/cartographer/commit/dadf441b9657799c30509408fcd6e3211d4ea377)), closes [#2343](https://github.com/BeppeTemp/cartographer/issues/2343)
* classify the lineage source comparisons for plugin sources ([508b2d8](https://github.com/BeppeTemp/cartographer/commit/508b2d8bd89e226c3a4e255120ffca936cca2d46))
* connect hints --ca-file on the macOS verifier's untyped trust failure ([b026cd8](https://github.com/BeppeTemp/cartographer/commit/b026cd87341c69105a7988a741f72f676df95ad3)), closes [#2423](https://github.com/BeppeTemp/cartographer/issues/2423)
* connect prints the setup hint only for a refused connection ([7e591ac](https://github.com/BeppeTemp/cartographer/commit/7e591acc7dc7ff9509b788a7ae61fb03dd22d24a)), closes [#2444](https://github.com/BeppeTemp/cartographer/issues/2444)
* disconnect keeps a directory that existed before the connect ([edc629d](https://github.com/BeppeTemp/cartographer/commit/edc629d82b93af5e0c4d54fca62dc665c34e4501)), closes [#2403](https://github.com/BeppeTemp/cartographer/issues/2403)
* doctor does not report the instructions block of a transversal KB as an unbound residue ([cc23c79](https://github.com/BeppeTemp/cartographer/commit/cc23c7911246ade4fd0a7c14df7ef0c9791bafd1)), closes [#2432](https://github.com/BeppeTemp/cartographer/issues/2432)
* doctor lists a corrupted MCP marker block, and a certificate failure is not "unreachable" ([59710f9](https://github.com/BeppeTemp/cartographer/commit/59710f9d3191e94af9d7895d4d4d049d37bc0145)), closes [#2450](https://github.com/BeppeTemp/cartographer/issues/2450)
* end a Surveyor run as budget when a task refuses for want of budget ([069e885](https://github.com/BeppeTemp/cartographer/commit/069e885e5ea14db45bd644f4cec7cd9320756929)), closes [#2380](https://github.com/BeppeTemp/cartographer/issues/2380)
* every printed `workspace bind` fix line names own KBs only and repeats the lineage options ([3376c23](https://github.com/BeppeTemp/cartographer/commit/3376c23a1df1bc25f4ea09557be0bec08d76e509))
* kb rename and kb unmount carry the per-KB options with the name ([db478e3](https://github.com/BeppeTemp/cartographer/commit/db478e34f624da347d80ef97d7b33cc4a193c6ac)), closes [#2424](https://github.com/BeppeTemp/cartographer/issues/2424)
* kb rename without a server config still rewrites the client bindings ([f2eceac](https://github.com/BeppeTemp/cartographer/commit/f2eceac33df113932cea63dc762bff79065ec2a7)), closes [#2358](https://github.com/BeppeTemp/cartographer/issues/2358)
* lineage KBs leave a tracked instructions block, in sync and in status ([508b2d8](https://github.com/BeppeTemp/cartographer/commit/508b2d8bd89e226c3a4e255120ffca936cca2d46))
* never write generated client state through a symlink ([0e69d24](https://github.com/BeppeTemp/cartographer/commit/0e69d24e05cb03e71d53f1cd25850407702a4364)), closes [#2365](https://github.com/BeppeTemp/cartographer/issues/2365)
* providers that share one instructions file write one merged block ([bb8a9b1](https://github.com/BeppeTemp/cartographer/commit/bb8a9b181f0e91775b2df03a71e632e233776bb8))
* rewrite the workspace exclude block after the apply loop ([fd17871](https://github.com/BeppeTemp/cartographer/commit/fd17871deb8890a67862ed105b5f4527ec4d065d)), closes [#2372](https://github.com/BeppeTemp/cartographer/issues/2372)
* stop TestCall_SlowServerIsNotReportedUnreachable flaking on loaded runners ([5de5634](https://github.com/BeppeTemp/cartographer/commit/5de56348b826dc01f4c03599c15df88dd7f3ef6d)), closes [#2387](https://github.com/BeppeTemp/cartographer/issues/2387)
* sync names a corrupted marker block, not a symlink, when it refuses an MCP config ([895c813](https://github.com/BeppeTemp/cartographer/commit/895c8131ab955ebec1aa299522b51e82202a2ac4)), closes [#2422](https://github.com/BeppeTemp/cartographer/issues/2422)
* sync says every followed KB leaves only when a provider follows the server ([5c55328](https://github.com/BeppeTemp/cartographer/commit/5c55328873a13ecedadb66e54174f6688f1f7a0a)), closes [#2401](https://github.com/BeppeTemp/cartographer/issues/2401)
* the lineage e2e binds the tracked repository itself ([508b2d8](https://github.com/BeppeTemp/cartographer/commit/508b2d8bd89e226c3a4e255120ffca936cca2d46))
* the tray logs when an Agents row changes state ([54df243](https://github.com/BeppeTemp/cartographer/commit/54df24320c4220cb5d061c71d4cbe7fd6f727f2c)), closes [#2356](https://github.com/BeppeTemp/cartographer/issues/2356)
* upgrade-repair installs the status icon on a connected client-only machine ([6a281fc](https://github.com/BeppeTemp/cartographer/commit/6a281fc9d8beda5eddfcc90e6c78274596b1d8e3)), closes [#2357](https://github.com/BeppeTemp/cartographer/issues/2357)


### Server & KB

#### Features

* logNameStatus reads the Surveyor-Run trailer into CommitChanges.SurveyorRun ([2162e3a](https://github.com/BeppeTemp/cartographer/commit/2162e3a559f455649846e6dddc947d23e7c2ac4b))
* a KB declares the KBs it depends on in settings.yaml ([648765d](https://github.com/BeppeTemp/cartographer/commit/648765d4bd979b9362ce8f353fedc1035d9d5a48))
* an alias-named cross-KB link honours the KB's relation remote ([f61f688](https://github.com/BeppeTemp/cartographer/commit/f61f6888611a99ecb9a79e6a109888cb1b335502))
* cross-KB link syntax, extraction and graph storage ([77eae69](https://github.com/BeppeTemp/cartographer/commit/77eae69f6a48f0769dd2441b3f7094f55dc8f996))
* CrossTarget and CrossTargets say whether a mounted KB holds the page, an unknown target never reads as missing ([b75ae12](https://github.com/BeppeTemp/cartographer/commit/b75ae12cec832af3fd67afb2a0dc580ccce5bf3a))
* dashboard files with a validated widget schema ([ead0f8f](https://github.com/BeppeTemp/cartographer/commit/ead0f8f61b0606181a01d56bb1823ea47294af51))
* dashboard patch ops, applied all-or-nothing ([597c50f](https://github.com/BeppeTemp/cartographer/commit/597c50fe1e2999aace9bcdef592358bfd8727f2c))
* DashboardFileOps turns a dashboard file into creation ops ([6f3a366](https://github.com/BeppeTemp/cartographer/commit/6f3a36672520e143c795945af521bfe27e06a64c))
* KB.DashboardsStamp and the revision token folds it, from one ReadDir and never lintInputsStamp ([c3927dd](https://github.com/BeppeTemp/cartographer/commit/c3927dd900ddf77a0389da3a0fc8bd45614bd0ad))
* KB.ReadDashboard and KB.ListDashboards refuse symlinks and non-regular files ([ead0f8f](https://github.com/BeppeTemp/cartographer/commit/ead0f8f61b0606181a01d56bb1823ea47294af51))
* mounts let a KB reach its sibling KBs, aliases included ([89c90ad](https://github.com/BeppeTemp/cartographer/commit/89c90ade628563d93263a71fc9470cf186048d17))
* Mounts, NewMounts, (*KB).SetMounts, Mounts and MountName ([89c90ad](https://github.com/BeppeTemp/cartographer/commit/89c90ade628563d93263a71fc9470cf186048d17))
* ParseCrossLink reads [[kb:&lt;name&gt;[@&lt;server&gt;]/&lt;id&gt;]], the server qualifier reserved and resolving nowhere ([77eae69](https://github.com/BeppeTemp/cartographer/commit/77eae69f6a48f0769dd2441b3f7094f55dc8f996))
* resolve a KB's dependencies against the mounted KBs ([e912a6a](https://github.com/BeppeTemp/cartographer/commit/e912a6a139391894851a75f942e76aa78ca5d170))
* resolve cross-KB links against the mounted KBs ([b75ae12](https://github.com/BeppeTemp/cartographer/commit/b75ae12cec832af3fd67afb2a0dc580ccce5bf3a))
* retarget cross-KB links in a body and follow a renamed KB's alias under its relation guard ([f61f688](https://github.com/BeppeTemp/cartographer/commit/f61f6888611a99ecb9a79e6a109888cb1b335502))
* RewriteCrossLinks and InternalizeCrossLinks, never the self-named form ([f61f688](https://github.com/BeppeTemp/cartographer/commit/f61f6888611a99ecb9a79e6a109888cb1b335502))
* table and timeline in the widget schema, with table columns judged as field names and date_field accepted by a timeline ([3600e47](https://github.com/BeppeTemp/cartographer/commit/3600e4732784bab3ce9160a9f22e3225cc367b1a))
* the links widget type with an ids list, validated (1 to 50 ids of this KB, no query keys) ([a1682df](https://github.com/BeppeTemp/cartographer/commit/a1682dfdea4f68d876c454b37b1e15899831a64f))
* update merges the given keys of a widget and null removes one ([597c50f](https://github.com/BeppeTemp/cartographer/commit/597c50fe1e2999aace9bcdef592358bfd8727f2c))
* ValidateDashboard accepts kb:&lt;name&gt;/&lt;id&gt; in a links widget ([2fd2f73](https://github.com/BeppeTemp/cartographer/commit/2fd2f73bb6340bffb98940fd654452946010dfb1))
* which mounted KBs link to a KB ([ed48b8d](https://github.com/BeppeTemp/cartographer/commit/ed48b8db40659b3e0eccebf0524bdb1b45e6ca3d))

#### Bug Fixes

* `kb rename` drops the exclude entry when the new name is already bound in the same binding ([03d9881](https://github.com/BeppeTemp/cartographer/commit/03d98815d75e03199bbf1a34b8e0fabbbd35eb94))
* a file:// remote is refused because a remote key needs a host ([53b62cc](https://github.com/BeppeTemp/cartographer/commit/53b62cc122b4d675ec347c2738521a04c14a27d6)), closes [#2462](https://github.com/BeppeTemp/cartographer/issues/2462)
* a key written below the settings block does not duplicate it ([5f9711b](https://github.com/BeppeTemp/cartographer/commit/5f9711b4d1ea5c0f6baa24f2c55453e326cc6e7d)), closes [#2367](https://github.com/BeppeTemp/cartographer/issues/2367)
* depends_on settings findings follow the default branch read the relations use ([2fb397f](https://github.com/BeppeTemp/cartographer/commit/2fb397fcfa7714345becde1e5bd1f1ff6e7e8953)), closes [#2465](https://github.com/BeppeTemp/cartographer/issues/2465)
* relation reasons name the mounted KB, and a fresh remote warns nothing ([8577823](https://github.com/BeppeTemp/cartographer/commit/85778235d48c40fb645039eff2d8cc5689468bae)), closes [#2427](https://github.com/BeppeTemp/cartographer/issues/2427)


### General

#### Features

* **cmd:** serve wires the mounts with the aliases of the server state ([89c90ad](https://github.com/BeppeTemp/cartographer/commit/89c90ade628563d93263a71fc9470cf186048d17))
* **contract:** a Relations wire type mirrors the view without importing the data plane ([6d7135e](https://github.com/BeppeTemp/cartographer/commit/6d7135e135235e41696ec7c843dac6c61b59013d))
* **docs:** openapi and control-plane describe `relations` and `relations_unavailable` on the `/kbs` row ([567246e](https://github.com/BeppeTemp/cartographer/commit/567246ea5d0e9dba67642c88cf3b95a0b8236cc2))
* **main:** a loopback health listener for the probes of a TLS server ([90850e6](https://github.com/BeppeTemp/cartographer/commit/90850e612de6fea5beee195b0badb61fac515345))
* **main:** add the tls settings of the HTTP server ([17f12c4](https://github.com/BeppeTemp/cartographer/commit/17f12c48c13e406602d369ad30e467737eb10dd8))
* **main:** core.Preset carries Dashboards; Kind and Create are empty for a dashboard-only preset ([1f07241](https://github.com/BeppeTemp/cartographer/commit/1f072411a8a973c1c6aba53eafc1a7c0c042cef5))
* **main:** derive the loopback health address with config.TLSHealthAddr and Config.LocalProbeAddr ([17f12c4](https://github.com/BeppeTemp/cartographer/commit/17f12c48c13e406602d369ad30e467737eb10dd8))
* **main:** let the Surveyor trust a private CA ([7609215](https://github.com/BeppeTemp/cartographer/commit/7609215ce29d059e80010988c132db254045321e))
* **main:** load and preview the dashboards of a server plugin preset ([1f07241](https://github.com/BeppeTemp/cartographer/commit/1f072411a8a973c1c6aba53eafc1a7c0c042cef5))
* **main:** load the TLS certificate from the credentials directory and reload it ([a34c7e7](https://github.com/BeppeTemp/cartographer/commit/a34c7e7625417d28705c5d67b2099f9f0251b15d))
* **main:** point the local health checks at the health listener ([71b8564](https://github.com/BeppeTemp/cartographer/commit/71b856499d9b644766fd7b1f63dacaf15dc66e57))
* **main:** serve TLS natively and announce https URLs ([856c167](https://github.com/BeppeTemp/cartographer/commit/856c167e4f5e3ee688a5b2f407d076611def40d7))
* **main:** server.ca_file key, connect --ca-file kept by reconnect, load hook, doctor expiry warning ([1dba4d0](https://github.com/BeppeTemp/cartographer/commit/1dba4d0c94c4cf7ef9046220cb25466d2fc15443))
* **surveyor:** RunnerOptions.RunCallers scopes the writes of one run, and the task metric line carries run=&lt;id&gt; ([549848d](https://github.com/BeppeTemp/cartographer/commit/549848d806555f2673d5334143232630b659a9ae))
* **testkbs:** the generated fleet seeds 20 days of counters, which make dev copies into the data directory ([b799298](https://github.com/BeppeTemp/cartographer/commit/b7992986bf4340fdd0ffdbc2540b746a701c8cb1))

#### Bug Fixes

* a system poll's model failure is a model_failed feed_error with a short retry ([49a6cbb](https://github.com/BeppeTemp/cartographer/commit/49a6cbbf0f4fff8869ad2860dc0aee083569bff8)), closes [#2389](https://github.com/BeppeTemp/cartographer/issues/2389)
* **docs:** 0.30 audit — routes, doctor rows, connect --kb all help, bundled skills, upgrade note ([dc7031e](https://github.com/BeppeTemp/cartographer/commit/dc7031ecb53156e9f809ad7eb4abd76e88ea25c8)), closes [#2469](https://github.com/BeppeTemp/cartographer/issues/2469)
* **docs:** a shared instructions file holds the KB sections of every sharer ([36f5aa4](https://github.com/BeppeTemp/cartographer/commit/36f5aa4b9dc10244e8f33b7760cfe95b03f7e6e6))
* **docs:** D2474 and D1550 record their amends relation ([06d7af1](https://github.com/BeppeTemp/cartographer/commit/06d7af1e6198de63e32510f85f4815708ed03671))
* **docs:** define the Surveyor unit map and the poll prerequisites ([64baeea](https://github.com/BeppeTemp/cartographer/commit/64baeea7fc82e34e6d010aa1547a4b91aefaf3d5)), closes [#2383](https://github.com/BeppeTemp/cartographer/issues/2383)
* **docs:** the health listener of a TLS server serves /ready under the same auth as the public one ([88e9eb0](https://github.com/BeppeTemp/cartographer/commit/88e9eb07bc4896f60cba277ed9c5affe3bf3d2b1)), closes [#2429](https://github.com/BeppeTemp/cartographer/issues/2429)
* **main:** compare bearer token digests in constant time ([d548e68](https://github.com/BeppeTemp/cartographer/commit/d548e6892b94528d9870c0e21a710132d588f738))
* **main:** give TestSink_AwaitAndAck room for two batches ([6bfa14b](https://github.com/BeppeTemp/cartographer/commit/6bfa14bacb50898b9c0d8df2ab730d2152ca1549)), closes [#2397](https://github.com/BeppeTemp/cartographer/issues/2397)
* record a failed model call on the feed and retry it soon ([fd43d4b](https://github.com/BeppeTemp/cartographer/commit/fd43d4b443e31844adde2c7755ba16608fe335b4)), closes [#2379](https://github.com/BeppeTemp/cartographer/issues/2379)
* show the shaping call the text of the entry it shapes ([8105be0](https://github.com/BeppeTemp/cartographer/commit/8105be06a8a37f03cba6b17796938fe3fcedb825)), closes [#2378](https://github.com/BeppeTemp/cartographer/issues/2378)

## [0.29.2](https://github.com/BeppeTemp/cartographer/compare/v0.29.1...v0.29.2) (2026-11-24)


### Atlas

#### Bug Fixes

* a template card counts and filters the pages of its type whatever the case ([c9f3bb1](https://github.com/BeppeTemp/cartographer/commit/c9f3bb12c49e175047e9f6fb72d5326186b561ec)), closes [#2285](https://github.com/BeppeTemp/cartographer/issues/2285)
* one close button on the inspector sheet on a narrow screen ([5a3a390](https://github.com/BeppeTemp/cartographer/commit/5a3a390857514e34ebf12ab90a77b6ca2b6e9a86))


### MCP tools

#### Bug Fixes

* widen the SSE stream wait in apistream_test to 20s ([0178bac](https://github.com/BeppeTemp/cartographer/commit/0178baceedc5a22d19957615ea78f6c5d12778e0)), closes [#2329](https://github.com/BeppeTemp/cartographer/issues/2329)


### Lint & repair

#### Bug Fixes

* kb_review skips ingest units and ISO hours in review checks ([216cdeb](https://github.com/BeppeTemp/cartographer/commit/216cdebf897e002bed01285b3f8ce977e8f964aa)), closes [#2288](https://github.com/BeppeTemp/cartographer/issues/2288)


### Client & CLI

#### Bug Fixes

* approve judges the artifact name collision per projection ([ec2ae23](https://github.com/BeppeTemp/cartographer/commit/ec2ae23f3ba1ba27cec16ddd0c16ebd39bb36abc)), closes [#2306](https://github.com/BeppeTemp/cartographer/issues/2306)
* kb secrets init words an unknown KB and a 401 like the server path ([a621c0e](https://github.com/BeppeTemp/cartographer/commit/a621c0ea8a71239dfdbc7f9f68cfd62eb811db87)), closes [#2284](https://github.com/BeppeTemp/cartographer/issues/2284)
* match a local KB by its exact name on the offline kb commands ([98be02a](https://github.com/BeppeTemp/cartographer/commit/98be02aab51f557700ad6476f7af5d263c4776d1)), closes [#2345](https://github.com/BeppeTemp/cartographer/issues/2345) [#2346](https://github.com/BeppeTemp/cartographer/issues/2346)
* scope the session-start sync to its client and gate it by a 10-minute stamp ([18cb78c](https://github.com/BeppeTemp/cartographer/commit/18cb78c921167a07bbc2fe26ef9451a2348c1cec)), closes [#2340](https://github.com/BeppeTemp/cartographer/issues/2340)


### Server & KB

#### Bug Fixes

* a link target starting with `kb:` is not a concept id of this KB ([6efdae1](https://github.com/BeppeTemp/cartographer/commit/6efdae11c26b8cc834c4619b166bf9e93d52b709)), closes [#2335](https://github.com/BeppeTemp/cartographer/issues/2335)


### General

#### Bug Fixes

* a quiet Surveyor run writes no closing log entry ([ef3dcb9](https://github.com/BeppeTemp/cartographer/commit/ef3dcb99b2bf781047d33b6f2d44d600374bb23a)), closes [#2283](https://github.com/BeppeTemp/cartographer/issues/2283)
* **docs:** the decision-citation check reads a number of any length ([bfa8aa0](https://github.com/BeppeTemp/cartographer/commit/bfa8aa0ce0a338e9fb174d12fbadb06dadf6257c)), closes [#2299](https://github.com/BeppeTemp/cartographer/issues/2299)
* Surveyor supersede, orphaned claims, quiet polls, repair summary, author ([bc6474f](https://github.com/BeppeTemp/cartographer/commit/bc6474fb481c243e2355dd6c3ce11a72c726cdc0)), closes [#2279](https://github.com/BeppeTemp/cartographer/issues/2279)
* warn, not refuse or pass in silence, on three edge cases ([1b3af74](https://github.com/BeppeTemp/cartographer/commit/1b3af74883c96b60b4f4123645387711f2d9dbf6)), closes [#2278](https://github.com/BeppeTemp/cartographer/issues/2278)


### Miscellaneous Chores

* **deps:** bump the github-actions group (setup-go, codeql-action, semantic-pull-request) ([3e22aba](https://github.com/BeppeTemp/cartographer/commit/3e22aba769887ca86e3e8fdb4f9ac85e6829b5a9))

## [0.29.1](https://github.com/BeppeTemp/cartographer/compare/v0.29.0...v0.29.1) (2026-11-18)


### Bug Fixes

* **ci:** the chart job logs in to ghcr.io before attesting the chart ([5b05de6](https://github.com/BeppeTemp/cartographer/commit/5b05de6b87347a1d919746e8b222bade55948686)), closes [#2272](https://github.com/BeppeTemp/cartographer/issues/2272)

## [0.29.0](https://github.com/BeppeTemp/cartographer/compare/v0.28.0...v0.29.0) (2026-11-18)


### ⚠ BREAKING CHANGES

* **mcp:** sync_apply is gone from the tool registry, the policy classes, the advanced-tool list and the local-only authorizer
* **mcp:** the sync_apply MCP tool is removed; materialize with `cartographer sync` on the machine whose files they are.
* **client:** remove the TUI dashboard; bare cartographer prints a short status and the usage

### Atlas

#### Features

* a Components view lists what is deployed, its runs, alarms and protocol skew ([3a6f4ca](https://github.com/BeppeTemp/cartographer/commit/3a6f4cabc7e4c8e8adb7529ca239aea6cb317ab4))
* a Draft report action on the Surveyor's report candidates ([f350b48](https://github.com/BeppeTemp/cartographer/commit/f350b482301b459dc70a23d1a6f7d697edd9c252))
* a plugin declares read-only views and external-app entries as data ([1bf6cde](https://github.com/BeppeTemp/cartographer/commit/1bf6cde701f363c5122dc31d900e9b8e1cbf205e))
* a Plugins tab in Settings with each component's approval state ([7fe59ff](https://github.com/BeppeTemp/cartographer/commit/7fe59ff2bad45c37ed63c5bc2d2d0bf423671090))
* a rail group of plugin views and external-app links, four fixed renderers ([78e23f4](https://github.com/BeppeTemp/cartographer/commit/78e23f43a2d33af02c8abeb471d5f8a3e3b14c8d))
* clusters are drawn as sized super-nodes and unfold on click or zoom ([c0f0ceb](https://github.com/BeppeTemp/cartographer/commit/c0f0ceb4d99bd066480c9d76b3b8fdd1b4c9b165)), closes [#1962](https://github.com/BeppeTemp/cartographer/issues/1962)
* Health built on components and maintenance ([e40088a](https://github.com/BeppeTemp/cartographer/commit/e40088abad867e7a3a7b2546b0f2c36ee01fcb20))
* Health reads who maintains the KB and warns when an expected Surveyor is silent ([e40088a](https://github.com/BeppeTemp/cartographer/commit/e40088abad867e7a3a7b2546b0f2c36ee01fcb20))
* large KBs open as a mixed graph of cluster super-nodes and plain concepts ([53444e3](https://github.com/BeppeTemp/cartographer/commit/53444e358f9953f33d069c79ebd00a25cd92af6e))
* opening a large KB's graph answers from a server cache and asks once ([53444e3](https://github.com/BeppeTemp/cartographer/commit/53444e358f9953f33d069c79ebd00a25cd92af6e))
* Settings, Health, Activity and Surveyor runs pages reworked ([53444e3](https://github.com/BeppeTemp/cartographer/commit/53444e358f9953f33d069c79ebd00a25cd92af6e))
* Surveyor sources in Settings, runs in Activity only when there are runs ([af84a1f](https://github.com/BeppeTemp/cartographer/commit/af84a1f3dbf1ac866c209af5728c1ccce2a9979d))
* Surveyor state and alarms in the Work panel ([af84a1f](https://github.com/BeppeTemp/cartographer/commit/af84a1f3dbf1ac866c209af5728c1ccce2a9979d))
* the Atlas draws plugin views and opens external apps ([78e23f4](https://github.com/BeppeTemp/cartographer/commit/78e23f43a2d33af02c8abeb471d5f8a3e3b14c8d))
* the Atlas loads the clustered graph above the threshold and keeps its unfold set ([2782111](https://github.com/BeppeTemp/cartographer/commit/278211183a8dac068544ab282cd3283dbdbf48a6)), closes [#1962](https://github.com/BeppeTemp/cartographer/issues/1962)
* the Atlas names Meridian and Compass ([0a02203](https://github.com/BeppeTemp/cartographer/commit/0a02203d41c3fbe8b930bf3feb1ba1fb36781b0d))
* the Atlas tour covers the Surveyor tab and a Surveyor-at-work animation is recorded ([52689d6](https://github.com/BeppeTemp/cartographer/commit/52689d664abc4ebb36d336f224725ef393e0fe17))
* the Atlas wears the active branding plugin's logo and company name ([53444e3](https://github.com/BeppeTemp/cartographer/commit/53444e358f9953f33d069c79ebd00a25cd92af6e))
* the Components panel, rail entry and view state ([3a6f4ca](https://github.com/BeppeTemp/cartographer/commit/3a6f4cabc7e4c8e8adb7529ca239aea6cb317ab4))
* the No remote indicator names the kb attach command ([abf686e](https://github.com/BeppeTemp/cartographer/commit/abf686eba32ec5dacb97da0497d7195c46a87668))
* the server loads the atlas side of pinned plugins and refuses a view that is not over a public GET route ([a4405be](https://github.com/BeppeTemp/cartographer/commit/a4405be9d7bc66e73eda54d5ba3bb7bea1aeb462))
* the Surveyor's sources, runs and alarms in Settings, Activity and Work ([af84a1f](https://github.com/BeppeTemp/cartographer/commit/af84a1f3dbf1ac866c209af5728c1ccce2a9979d))
* the UI API lists approved views, apps and installed plugins ([a4405be](https://github.com/BeppeTemp/cartographer/commit/a4405be9d7bc66e73eda54d5ba3bb7bea1aeb462))
* the worker's settings in the Settings page ([#1413](https://github.com/BeppeTemp/cartographer/issues/1413)) ([ce834c9](https://github.com/BeppeTemp/cartographer/commit/ce834c9132b129883504592e5a8ae59ec2d7c917))
* views and apps are data-only points of a plugin's atlas side ([1bf6cde](https://github.com/BeppeTemp/cartographer/commit/1bf6cde701f363c5122dc31d900e9b8e1cbf205e))
* workers, feeds in error and who maintains the KB ([#1411](https://github.com/BeppeTemp/cartographer/issues/1411)) ([f52022f](https://github.com/BeppeTemp/cartographer/commit/f52022ffbb69ed00548ca0e2692ad30158978795))

#### Bug Fixes

* a transition interrupted by another starts from what is drawn ([165e80b](https://github.com/BeppeTemp/cartographer/commit/165e80b62b075774d45601284b7cd22e48bcd6bd)), closes [#2081](https://github.com/BeppeTemp/cartographer/issues/2081)
* the Atlas source hash lists tracked files with a clean git environment ([d511dd6](https://github.com/BeppeTemp/cartographer/commit/d511dd6e7ec42853d9a36c9bc1a9c0b601c3303e))
* the release history tests no longer boot the whole app to test one sheet ([34983be](https://github.com/BeppeTemp/cartographer/commit/34983bea9ea83f9d157e01c35ee178db4ebad8bf)), closes [#1899](https://github.com/BeppeTemp/cartographer/issues/1899)
* the Surveyor tour opens the collapsed day before expecting the perimeter ([b7d534a](https://github.com/BeppeTemp/cartographer/commit/b7d534ad7d523b32e3049f499e6320dc44e3d700)), closes [#2103](https://github.com/BeppeTemp/cartographer/issues/2103)
* the Surveyors tab stops polling while the page is hidden ([ff9ceb3](https://github.com/BeppeTemp/cartographer/commit/ff9ceb37670655290c6f5351302d195035088e71))


### MCP tools

#### Features

* a bridge can ask for the operating guide in initialize ([120ecfc](https://github.com/BeppeTemp/cartographer/commit/120ecfc05fb6c9c19699d4e19394bf5a8e1b8571)), closes [#1805](https://github.com/BeppeTemp/cartographer/issues/1805)
* a clustered graph route cached by generation and visibility ([79e1ae8](https://github.com/BeppeTemp/cartographer/commit/79e1ae830c9d80abe4507bb3eb27dcc1590ba289))
* a component route refuses a token of the wrong kind ([3951a18](https://github.com/BeppeTemp/cartographer/commit/3951a1831c9775996da39fcb3338b464b8361325))
* a CORS allow-list for the read API ([fcd3dfd](https://github.com/BeppeTemp/cartographer/commit/fcd3dfd4ee8de60105209bdb37d450f5467b65e4))
* a descriptor can declare the network it requires ([a497e72](https://github.com/BeppeTemp/cartographer/commit/a497e727d56dfbcfd3fbec13c6746e7dcfbafce7)), closes [#1911](https://github.com/BeppeTemp/cartographer/issues/1911)
* a hook registry decides by breaker, failure policy and dry-run ([357e531](https://github.com/BeppeTemp/cartographer/commit/357e531b829739a269b8981fcba25b231bacee45))
* a leaf package names the component routes, kinds, states and the N/N-1 rule ([76e456f](https://github.com/BeppeTemp/cartographer/commit/76e456f0d5c8019c453e7f421f5053c1442a1552))
* a newer Compass falls back to the 0.28 usage and client-settings routes against a 0.28 server ([76e456f](https://github.com/BeppeTemp/cartographer/commit/76e456f0d5c8019c453e7f421f5053c1442a1552))
* a public read-only /api/v1 behind api.enabled ([aaf3983](https://github.com/BeppeTemp/cartographer/commit/aaf3983b64271e4d8a7e33e82fd7157ab85064ef))
* a registry of expected components, with expected-but-silent as a health state ([23e0585](https://github.com/BeppeTemp/cartographer/commit/23e0585c595ecde438510b0dd816bbd82f22c114))
* a removedTools table beside legacyToolMessage points a caller of a removed tool at its replacement ([c565b9a](https://github.com/BeppeTemp/cartographer/commit/c565b9a37722f796280f9f62d42088e64f140546))
* a resumable per-KB event stream ([1d79529](https://github.com/BeppeTemp/cartographer/commit/1d795297bf8c7a53689505ed7f9044f2d9970de6))
* a role rule can withhold secrets ([c670d5a](https://github.com/BeppeTemp/cartographer/commit/c670d5ae28faa4eb9b1fd60b86fba746bc777839))
* a secret reference can be resolved by a hook ([1162c2c](https://github.com/BeppeTemp/cartographer/commit/1162c2c480a6dbc3fe3ddf8898814fecbc8cf72f))
* a token can be bound to an approved plugin as its service identity ([d7f4a46](https://github.com/BeppeTemp/cartographer/commit/d7f4a469513a4ae52a2d0fd65af7821ac5004d14))
* a token carries a kind and an optional expiry, enforced by the store ([1d14bda](https://github.com/BeppeTemp/cartographer/commit/1d14bda8c42fa5027ea2dec9b9068c5d733bc919))
* a trusted proxy supplies the user and groups, mapped to roles under the proxy token's ceiling ([74914c5](https://github.com/BeppeTemp/cartographer/commit/74914c577fddd855161730d63b3b11d03c0b2452))
* a versioned HTTP webhook transport with timeout, failure policy, breaker and dry-run ([d19a018](https://github.com/BeppeTemp/cartographer/commit/d19a018fdea054b4bc680a04cb08684ed685437b))
* a write can be vetoed by a hook, outside the KB lock ([12f06cd](https://github.com/BeppeTemp/cartographer/commit/12f06cdfe1386224b092741722887aedf1e183d5))
* an identity hook lists the request headers it is handed (headers, at most 8, never Authorization or Proxy-Authorization) ([30ff64c](https://github.com/BeppeTemp/cartographer/commit/30ff64cf6a81f4f02d958922745b8b0008ea5914))
* an identity hook supplies the user and groups behind a trusted proxy ([30ff64c](https://github.com/BeppeTemp/cartographer/commit/30ff64cf6a81f4f02d958922745b8b0008ea5914))
* an internal-error result carries a fixed hint that a report can be offered ([642dc12](https://github.com/BeppeTemp/cartographer/commit/642dc12b6af63366993300f808469df2b2687b0e))
* an OpenAPI document generated from the routes, with a contract test ([650adef](https://github.com/BeppeTemp/cartographer/commit/650adefeb1d3538e3a8a441ee20df1de3c6bfed7))
* bound the range read with MaxRangeCommits (5,000), past which it answers ErrRangeTooLarge ([2002896](https://github.com/BeppeTemp/cartographer/commit/200289683bd6da502b74c412f424f3bd12fc0c2d))
* cartographer mcp exec starts a descriptor with its secrets in the child environment ([08888ac](https://github.com/BeppeTemp/cartographer/commit/08888ac04525ae724a3f475430b67e04b0c771a6)), closes [#1911](https://github.com/BeppeTemp/cartographer/issues/1911)
* changes_since accepts a revision to continue from ([2002896](https://github.com/BeppeTemp/cartographer/commit/200289683bd6da502b74c412f424f3bd12fc0c2d))
* changes_since continues from a revision ([2002896](https://github.com/BeppeTemp/cartographer/commit/200289683bd6da502b74c412f424f3bd12fc0c2d))
* descriptors take env_literal and ${secret:} references ([d5962b1](https://github.com/BeppeTemp/cartographer/commit/d5962b13083e21c03ca81ffadfbaa5ad03fd3e32))
* emit the launcher for secret references and for clients without header support ([34eb8b0](https://github.com/BeppeTemp/cartographer/commit/34eb8b039af9a74e223ef5b97aaff5a3f9f8f770)), closes [#1911](https://github.com/BeppeTemp/cartographer/issues/1911)
* env_literal for non-secret constants and a validated secret reference syntax in mcp descriptors ([d5962b1](https://github.com/BeppeTemp/cartographer/commit/d5962b13083e21c03ca81ffadfbaa5ad03fd3e32)), closes [#1911](https://github.com/BeppeTemp/cartographer/issues/1911)
* GET /kbs/{kb}/components replaces /surveyors ([3951a18](https://github.com/BeppeTemp/cartographer/commit/3951a1831c9775996da39fcb3338b464b8361325))
* GET /kbs/{kb}/graph/clusters with unfold and focus, bounded to a few hundred elements ([79e1ae8](https://github.com/BeppeTemp/cartographer/commit/79e1ae830c9d80abe4507bb3eb27dcc1590ba289)), closes [#1962](https://github.com/BeppeTemp/cartographer/issues/1962)
* kb_repair check auto runs the same staged repair as the timer ([d275ce5](https://github.com/BeppeTemp/cartographer/commit/d275ce5e2d3acf72d909c029a184cc02e8532ec7))
* kb_review reports an old ID still cited after a concept_move ([06d1df2](https://github.com/BeppeTemp/cartographer/commit/06d1df26589727eb677299384886c074d5c6c08f))
* kb_status gives the Atlas link of its KB when the server serves it ([0feafda](https://github.com/BeppeTemp/cartographer/commit/0feafda3883c772186a65d8a92d4062cdc66b089)), closes [#1945](https://github.com/BeppeTemp/cartographer/issues/1945)
* maintenance.auto_repair switches the background repair, and kb_repair gains check auto ([d275ce5](https://github.com/BeppeTemp/cartographer/commit/d275ce5e2d3acf72d909c029a184cc02e8532ec7))
* maintenance.auto_repair, default on, switches the background repair timer ([d275ce5](https://github.com/BeppeTemp/cartographer/commit/d275ce5e2d3acf72d909c029a184cc02e8532ec7))
* mcp exec bridges stdio to an HTTP descriptor with headers ([4967d59](https://github.com/BeppeTemp/cartographer/commit/4967d59a9179c1b483c9d74067cdfd8df21400f1)), closes [#1911](https://github.com/BeppeTemp/cartographer/issues/1911)
* mcp probe resolves variables and classifies network and TLS errors ([fa660b5](https://github.com/BeppeTemp/cartographer/commit/fa660b5a5065d08f4cbb5122c2994a7be090089e)), closes [#1911](https://github.com/BeppeTemp/cartographer/issues/1911)
* mcp probe runs initialize and tools/list as the client would ([95a12a9](https://github.com/BeppeTemp/cartographer/commit/95a12a9d78c60e88d3043ca62dbb8482b9aaacf9)), closes [#1911](https://github.com/BeppeTemp/cartographer/issues/1911)
* Meridian accepts and exposes the recent runs and alarms of a Surveyor ([ca9d41f](https://github.com/BeppeTemp/cartographer/commit/ca9d41f18b2ef2a9d6103c82896545b64618692a))
* Meridian keeps bounded report candidates and builds a redacted draft ([b1e6a28](https://github.com/BeppeTemp/cartographer/commit/b1e6a289bd1e5a80c3307bcef5f71aabd8d93d1c))
* one versioned component route family with an integer protocol ([76e456f](https://github.com/BeppeTemp/cartographer/commit/76e456f0d5c8019c453e7f421f5053c1442a1552))
* per-KB components and maintenance objects, token kind enforced on the component routes ([3951a18](https://github.com/BeppeTemp/cartographer/commit/3951a1831c9775996da39fcb3338b464b8361325))
* per-user identity from a trusted proxy header ([74914c5](https://github.com/BeppeTemp/cartographer/commit/74914c577fddd855161730d63b3b11d03c0b2452))
* plugins pinned by digest in the server and Surveyor configs ([9df8728](https://github.com/BeppeTemp/cartographer/commit/9df8728671bcef36a28ed0b195877978d14593ed))
* plugins_dir and plugins pin a plugin by digest in the server and Surveyor configs ([9df8728](https://github.com/BeppeTemp/cartographer/commit/9df8728671bcef36a28ed0b195877978d14593ed))
* preset_list hands an approved preset to an authorised writer ([1e22506](https://github.com/BeppeTemp/cartographer/commit/1e2250694e9ec86b81e31bd9f26197a57dc32cf0))
* preset_list with a 256 KiB cap and an empty list when no plugin is pinned ([1e22506](https://github.com/BeppeTemp/cartographer/commit/1e2250694e9ec86b81e31bd9f26197a57dc32cf0))
* read the commits between a sha and HEAD ([2002896](https://github.com/BeppeTemp/cartographer/commit/200289683bd6da502b74c412f424f3bd12fc0c2d))
* records carry the principal kind and the token behind an identity ([a89ffc6](https://github.com/BeppeTemp/cartographer/commit/a89ffc6c4382d5f41939e4a5e72d810256e4cf07))
* reload tokens and roles without restart ([7935458](https://github.com/BeppeTemp/cartographer/commit/793545809bfc7b7df9dca46b7b6836ef54d92de9))
* remove the sync_apply tool; cartographer sync is the only materializer ([c565b9a](https://github.com/BeppeTemp/cartographer/commit/c565b9a37722f796280f9f62d42088e64f140546))
* resolve an approved descriptor and its secrets for a launch ([087d0cf](https://github.com/BeppeTemp/cartographer/commit/087d0cfd69dd8e27254b256f9b1ddebd227efd8a)), closes [#1911](https://github.com/BeppeTemp/cartographer/issues/1911)
* secret_resolve, secret_set, service_get resolution and the concept writers that name secret_refs or secrets_source answer secrets_restricted for such a token ([c670d5a](https://github.com/BeppeTemp/cartographer/commit/c670d5ae28faa4eb9b1fd60b86fba746bc777839))
* secrets_init writes and commits the KB's .sops.yaml ([5345b79](https://github.com/BeppeTemp/cartographer/commit/5345b79d63d5a7d3b9867950450e6dcd689e3688)), closes [#1911](https://github.com/BeppeTemp/cartographer/issues/1911)
* SIGHUP and a poll of the config file (auth.reload_interval, default 30s, 0 off) trigger a reload, logging counts by id and the 14-day expiry warning, and ignoring changes outside auth ([7935458](https://github.com/BeppeTemp/cartographer/commit/793545809bfc7b7df9dca46b7b6836ef54d92de9))
* sources array with origin, kind and last check on the Surveyor settings report ([73308d5](https://github.com/BeppeTemp/cartographer/commit/73308d59dbda3d52149d74acbfa15cc32e0d81c5))
* surveyor and client tokens are never admin, are KB-scoped and expire; a surveyor cannot change artifacts ([1d14bda](https://github.com/BeppeTemp/cartographer/commit/1d14bda8c42fa5027ea2dec9b9068c5d733bc919))
* sync_apply is gone from the tool registry, the policy classes, the advanced-tool list and the local-only authorizer ([c565b9a](https://github.com/BeppeTemp/cartographer/commit/c565b9a37722f796280f9f62d42088e64f140546))
* the audit chain is delivered to a sink, replayable from a cursor ([cc40c70](https://github.com/BeppeTemp/cartographer/commit/cc40c70620f277804ef1fd937b79a430f0d437ab))
* the audit log can be read after a cursor, with a wake-up on append ([bd481f0](https://github.com/BeppeTemp/cartographer/commit/bd481f0f2aba20525437170f8cc51393fd3e549d))
* the heartbeat carries the task kinds the Surveyor runs ([0a3ba84](https://github.com/BeppeTemp/cartographer/commit/0a3ba844c72a11d9a9bc9cd427a1916b06adeeee))
* the maintenance summary names who repairs ([3951a18](https://github.com/BeppeTemp/cartographer/commit/3951a1831c9775996da39fcb3338b464b8361325))
* the operator chooses where agent feedback goes, and internal errors invite a report ([642dc12](https://github.com/BeppeTemp/cartographer/commit/642dc12b6af63366993300f808469df2b2687b0e))
* the plugin token key is validated, schema-described and refused when its plugin is not pinned ([d7f4a46](https://github.com/BeppeTemp/cartographer/commit/d7f4a469513a4ae52a2d0fd65af7821ac5004d14))
* the server config declares hooks and builds their registry at start ([583b5c6](https://github.com/BeppeTemp/cartographer/commit/583b5c609e854aa486cc26a643265e5e00d63d4c))
* the server pauses its background repair for a KB a live Surveyor repairs ([6320ec7](https://github.com/BeppeTemp/cartographer/commit/6320ec7f2a4c9d478ec51b7298e70dda94c6b9f3))
* the Surveyor and Compass report under /api/component/v1; the 0.28 routes stay as aliases ([76e456f](https://github.com/BeppeTemp/cartographer/commit/76e456f0d5c8019c453e7f421f5053c1442a1552))
* the Surveyor reports its recipes and connectors ([73308d5](https://github.com/BeppeTemp/cartographer/commit/73308d59dbda3d52149d74acbfa15cc32e0d81c5))
* the token middleware exposes a re-check and OpenAPI describes event streams ([404f0ee](https://github.com/BeppeTemp/cartographer/commit/404f0ee58ee23820faa0e1b949a8a824b6892aca))
* token kinds, token expiry, and the rules of the non-human kinds ([1d14bda](https://github.com/BeppeTemp/cartographer/commit/1d14bda8c42fa5027ea2dec9b9068c5d733bc919))
* worker heartbeat, per-KB idle signal and artifact-write denial ([#1404](https://github.com/BeppeTemp/cartographer/issues/1404)) ([be6aaa0](https://github.com/BeppeTemp/cartographer/commit/be6aaa05294b1ab51a730dea94892630e1b89b8d))

#### Bug Fixes

* a failed commit's error names no server path, and sync.md says when instructions.md is in the block ([f71814e](https://github.com/BeppeTemp/cartographer/commit/f71814e784449c472370baf178a194f3b06e3a84)), closes [#2262](https://github.com/BeppeTemp/cartographer/issues/2262)
* a KB that cannot be mounted at start is skipped and reported, not fatal ([2d09c74](https://github.com/BeppeTemp/cartographer/commit/2d09c74b8d171abe0e76ab5aec124da2c43726ed)), closes [#1963](https://github.com/BeppeTemp/cartographer/issues/1963)
* a map contract never narrows the ingest fields the Surveyor writes ([d540f6d](https://github.com/BeppeTemp/cartographer/commit/d540f6d29ac2f73ea3e12baf2fbcc1b7563e60e7)), closes [#2245](https://github.com/BeppeTemp/cartographer/issues/2245)
* a map contract never narrows the Source lifecycle fields the server writes ([1446b35](https://github.com/BeppeTemp/cartographer/commit/1446b35bd7be15d254ba4cfeb8454b1c4a7932e1)), closes [#2226](https://github.com/BeppeTemp/cartographer/issues/2226)
* a multi-check kb_repair dry run lints the KB once ([54c7ae7](https://github.com/BeppeTemp/cartographer/commit/54c7ae7300eb5b932e8ecb5079558a2b21f98c86)), closes [#2070](https://github.com/BeppeTemp/cartographer/issues/2070)
* a push that does not leave is visible in status, doctor and the tray ([e81d035](https://github.com/BeppeTemp/cartographer/commit/e81d035476dd797ecc714ec15282cf41c4dd1859)), closes [#1964](https://github.com/BeppeTemp/cartographer/issues/1964)
* a write answered "not saved" leaves no file behind when a foreign index.lock refuses the restore ([b448caa](https://github.com/BeppeTemp/cartographer/commit/b448caac32eeaf6b6f3f036979e1a99511de94ef)), closes [#2241](https://github.com/BeppeTemp/cartographer/issues/2241)
* a write refused by a foreign HEAD.lock says nothing is left when the tree is clean ([948b45c](https://github.com/BeppeTemp/cartographer/commit/948b45c7e8742e14c40245289a00aa825262dd52)), closes [#2265](https://github.com/BeppeTemp/cartographer/issues/2265)
* advertise ingest_setup in the agent tools/list ([ec2769f](https://github.com/BeppeTemp/cartographer/commit/ec2769f84869e4f4547ac64fadda660dc99ae72e)), closes [#1942](https://github.com/BeppeTemp/cartographer/issues/1942)
* an unknown scope is refused and three messages say what to do ([bb79561](https://github.com/BeppeTemp/cartographer/commit/bb795610c25afc69b7008a2a005f8661217e50f1)), closes [#2239](https://github.com/BeppeTemp/cartographer/issues/2239)
* artifact_write refuses an agent whose frontmatter is not valid YAML ([57c54d3](https://github.com/BeppeTemp/cartographer/commit/57c54d3b9b178d72e63599943f29bc3f4ed42b9f)), closes [#1984](https://github.com/BeppeTemp/cartographer/issues/1984)
* build the mcpbridge test binding once, not per test ([e765127](https://github.com/BeppeTemp/cartographer/commit/e76512739285fb1824eb97ef0b5c3f1ac6a95a7d)), closes [#1847](https://github.com/BeppeTemp/cartographer/issues/1847)
* error and repair messages say what to do ([34705d7](https://github.com/BeppeTemp/cartographer/commit/34705d73eadb386508dc6dbb245921f49694c80a)), closes [#2184](https://github.com/BeppeTemp/cartographer/issues/2184)
* no commit sweeps in the files of a failed write while a foreign index.lock holds them ([5b5fba1](https://github.com/BeppeTemp/cartographer/commit/5b5fba1780f104be726720ec05fe2a1f010a712c)), closes [#2254](https://github.com/BeppeTemp/cartographer/issues/2254)
* say that index_entry needs a Map when the first folder is not one ([e15aed6](https://github.com/BeppeTemp/cartographer/commit/e15aed69d952dbd4b0d68d7ed3d4b5452f6dc02f)), closes [#1911](https://github.com/BeppeTemp/cartographer/issues/1911)
* server messages name the cause and malformed input is refused ([c80daf9](https://github.com/BeppeTemp/cartographer/commit/c80daf9cee94e090d92646b5875c17a295fb0a9e)), closes [#2194](https://github.com/BeppeTemp/cartographer/issues/2194)
* source_register returns its content_hash, and served texts name only tools a client can call ([04728c7](https://github.com/BeppeTemp/cartographer/commit/04728c741aef19f58f4a071b09773ea3b28a66dc)), closes [#2145](https://github.com/BeppeTemp/cartographer/issues/2145) [#2146](https://github.com/BeppeTemp/cartographer/issues/2146) [#2147](https://github.com/BeppeTemp/cartographer/issues/2147)
* the Atlas KB list and doctor read secrets state live, like kb_status ([a84002f](https://github.com/BeppeTemp/cartographer/commit/a84002f673fa58561a4119cf8ec21ccf9aa20fec)), closes [#2150](https://github.com/BeppeTemp/cartographer/issues/2150)
* the services namespace is exempt from unmapped_folder, malformed secret_refs are refused ([4fba42a](https://github.com/BeppeTemp/cartographer/commit/4fba42a10db47b0d53d942c97d16a5e3b7429ebf)), closes [#2223](https://github.com/BeppeTemp/cartographer/issues/2223)
* the write gate keys open_marker by page and count, and judges unknown_type like lint ([53db242](https://github.com/BeppeTemp/cartographer/commit/53db2426ec8020aa72b61e84463cf15cb1a983a7)), closes [#2220](https://github.com/BeppeTemp/cartographer/issues/2220)
* the write gate refuses a page in an undeclared map, gate_check applies one contradiction rule ([9683522](https://github.com/BeppeTemp/cartographer/commit/9683522e0a3a8728cd9ef3afd92a3cf13c7e961e)), closes [#2185](https://github.com/BeppeTemp/cartographer/issues/2185)
* the write gate stages into a private index, so a foreign index.lock cannot strand the real one ([1a00f89](https://github.com/BeppeTemp/cartographer/commit/1a00f89aa5c01c4a6f4fe12620c379c3c25c932f)), closes [#2222](https://github.com/BeppeTemp/cartographer/issues/2222)
* the write veto judges only calls that write; a control character in its reason becomes a space ([bc7cf86](https://github.com/BeppeTemp/cartographer/commit/bc7cf8657aeac1b4da2e9818bdaa50d9ff93a458)), closes [#2192](https://github.com/BeppeTemp/cartographer/issues/2192)
* validate and gate_check take the same scopes as lint and name no server path ([6b402d6](https://github.com/BeppeTemp/cartographer/commit/6b402d6440adaece2c5e9c4942cc615249169d94)), closes [#2255](https://github.com/BeppeTemp/cartographer/issues/2255)


### Lint & repair

#### Features

* a KB can require a scope prefix on its skills and agents, and doctor reports a workspace shadow ([951ad74](https://github.com/BeppeTemp/cartographer/commit/951ad74b28f87b0faec690978ae8005c05287668))
* artifact_prefix in a KB's settings.yaml makes a skill or agent without it a finding ([951ad74](https://github.com/BeppeTemp/cartographer/commit/951ad74b28f87b0faec690978ae8005c05287668))

#### Bug Fixes

* a Contradiction closes by resolution_status, and lint flags any other value ([2afe288](https://github.com/BeppeTemp/cartographer/commit/2afe28831a3d70188279cc315fa9c11dee4357a3)), closes [#2187](https://github.com/BeppeTemp/cartographer/issues/2187)
* a keyed type's own fields are not synonyms of provenance ([ab8cfa5](https://github.com/BeppeTemp/cartographer/commit/ab8cfa5e52df4027f925738e11e6b1439724a860)), closes [#2087](https://github.com/BeppeTemp/cartographer/issues/2087)
* a map's index page follows no template; source_register's duplicate returns content_hash ([55af827](https://github.com/BeppeTemp/cartographer/commit/55af827cc60d7f6db76ccf8a8d145a6936d61f57)), closes [#2175](https://github.com/BeppeTemp/cartographer/issues/2175)
* a multi-word glossary term covers its own words ([bfeb642](https://github.com/BeppeTemp/cartographer/commit/bfeb642daacc2ef8ccfb2fe4cf34b0736bec5a38)), closes [#1863](https://github.com/BeppeTemp/cartographer/issues/1863)
* a page's own status line is not a repeated fact ([5e62cb2](https://github.com/BeppeTemp/cartographer/commit/5e62cb232411739a6995770986c79f896a4f9831)), closes [#2072](https://github.com/BeppeTemp/cartographer/issues/2072)
* broken_link repairs [[map/]] to the map's own link ([6cee09f](https://github.com/BeppeTemp/cartographer/commit/6cee09fc66af2d5ad4f513fd6f8254c53bca3455)), closes [#2073](https://github.com/BeppeTemp/cartographer/issues/2073)
* do not report a citation-only line as a repeated_fact ([d099cdc](https://github.com/BeppeTemp/cartographer/commit/d099cdc0382e09b611dbe6f57364907f9317d3df)), closes [#1864](https://github.com/BeppeTemp/cartographer/issues/1864)
* machine_path ignores a home segment inside a relative path ([bc26589](https://github.com/BeppeTemp/cartographer/commit/bc26589bfb9e697c850bd57796135a6d38f9f925)), closes [#2247](https://github.com/BeppeTemp/cartographer/issues/2247)
* sibling variants told apart by a qualifier are not duplicate candidates ([07604e0](https://github.com/BeppeTemp/cartographer/commit/07604e0991605559d348a719374cf7940efb2512)), closes [#1842](https://github.com/BeppeTemp/cartographer/issues/1842)
* the mention scan reports a walk that did not finish ([f079bd6](https://github.com/BeppeTemp/cartographer/commit/f079bd60e9c69e9112fe3c10e74b5d180a695f3d)), closes [#1853](https://github.com/BeppeTemp/cartographer/issues/1853)
* title_quality flags a status word only in status position ([fe5cfdb](https://github.com/BeppeTemp/cartographer/commit/fe5cfdb64d60a23d3bdad21f446aaf8ebfc17250)), closes [#2071](https://github.com/BeppeTemp/cartographer/issues/2071)


### Client & CLI

#### Features

* `artifact_write` refuses an unknown client, a scalar or an empty `clients` list, and a file that came by git with a bad list is projected everywhere with a manifest issue ([bd7f586](https://github.com/BeppeTemp/cartographer/commit/bd7f5869d4c6faaa769cf3402125c8c7ae998eee))
* `cartographer help` groups the commands by component and the config output says Compass and Meridian ([32cef7a](https://github.com/BeppeTemp/cartographer/commit/32cef7af777d64550bdc0f2d617b6ed0d5de1135))
* a leaf package builds the bug-report destination URL ([d09896d](https://github.com/BeppeTemp/cartographer/commit/d09896d496a83b706a487d977f29cb45b8dc849a))
* a scheduled task that keeps the WSL distro alive ([df9faa4](https://github.com/BeppeTemp/cartographer/commit/df9faa47a63bec4770dc8d884c76c1c8fe5bf137))
* an agent can name the clients it is for ([bd7f586](https://github.com/BeppeTemp/cartographer/commit/bd7f5869d4c6faaa769cf3402125c8c7ae998eee))
* an MCP re-approval shows the diff from the last approved descriptor ([d5a3d75](https://github.com/BeppeTemp/cartographer/commit/d5a3d75f545500a568f6695f674ab06bfd4a8cd0))
* bare cartographer on a terminal prints a short status, then the usage ([daf23f1](https://github.com/BeppeTemp/cartographer/commit/daf23f1d18f47c2db51c83385195f1b59b085b79))
* cartographer call --batch, --instructions and several --describe names ([120ecfc](https://github.com/BeppeTemp/cartographer/commit/120ecfc05fb6c9c19699d4e19394bf5a8e1b8571))
* cartographer feedback prints a redacted draft and its URL ([35ddb06](https://github.com/BeppeTemp/cartographer/commit/35ddb0658835dc2f946ab4c788ba815b77019858))
* cartographer feedback substitutes every real value it knows and removes secrets ([35ddb06](https://github.com/BeppeTemp/cartographer/commit/35ddb0658835dc2f946ab4c788ba815b77019858))
* cartographer tray resolves the client config's server when no local service is installed ([181eb5e](https://github.com/BeppeTemp/cartographer/commit/181eb5e327f944a12523004e6c64490deb90dc7a))
* cartographer wsl keepalive holds the distro up and ensures the cron server ([bcd0460](https://github.com/BeppeTemp/cartographer/commit/bcd046087c190bbe4c4b216f37e7b06a1dba8b44))
* cartographer.exe service acts on the WSL server ([6afe0d6](https://github.com/BeppeTemp/cartographer/commit/6afe0d666534d962d3b43e43174ab2ec1ab52cd3))
* Compass reports its installed plugins and the Atlas Plugins tab shows them by component ([53444e3](https://github.com/BeppeTemp/cartographer/commit/53444e358f9953f33d069c79ebd00a25cd92af6e))
* connect installs the status icon and disconnect removes it ([5e215ed](https://github.com/BeppeTemp/cartographer/commit/5e215ed73a60283d372c65d6d16d3a413af0fda2))
* connect installs the status icon by default, with --no-tray remembered ([5e215ed](https://github.com/BeppeTemp/cartographer/commit/5e215ed73a60283d372c65d6d16d3a413af0fda2))
* connect on Windows recognises a server hosted in WSL ([3445e51](https://github.com/BeppeTemp/cartographer/commit/3445e517462a5565aa36370c6c33cf30179280d8))
* credential-named keys, e-mail addresses, scp-style remotes and host names are redacted whether or not the caller knows them ([f9fef8a](https://github.com/BeppeTemp/cartographer/commit/f9fef8a2062943442a30d0c3f1465c8985008e04))
* detect when the process runs inside WSL ([9f45bcb](https://github.com/BeppeTemp/cartographer/commit/9f45bcb76154227b68e5419ce87cf5ffb67add4d))
* doctor checks the WSL setup ([c96028d](https://github.com/BeppeTemp/cartographer/commit/c96028d63bdccc02397ac37a5aef00393df6dd34))
* doctor flags unresolved variables in approved MCP descriptors ([b5a1554](https://github.com/BeppeTemp/cartographer/commit/b5a15549559468e15c6912616d2bd7b20696394a)), closes [#1911](https://github.com/BeppeTemp/cartographer/issues/1911)
* doctor reports a KB agent or skill with the same name as one committed in a bound workspace ([951ad74](https://github.com/BeppeTemp/cartographer/commit/951ad74b28f87b0faec690978ae8005c05287668))
* kb secrets init enables secrets on a KB with one command ([69c288c](https://github.com/BeppeTemp/cartographer/commit/69c288cbe71fcad3dc411e92278c89192474b882)), closes [#1911](https://github.com/BeppeTemp/cartographer/issues/1911)
* name the copilot provider "GitHub Copilot (CLI, VS Code)" ([6352f2e](https://github.com/BeppeTemp/cartographer/commit/6352f2ee78b810e98707dca2c8bfedc4dc492255))
* project agents into .github/agents for the copilot provider ([4ec6cf1](https://github.com/BeppeTemp/cartographer/commit/4ec6cf1e9458e2eaa162901d5fb6221750882c4a))
* project the Copilot agent and hook cells VS Code reads in a trusted workspace ([4ec6cf1](https://github.com/BeppeTemp/cartographer/commit/4ec6cf1e9458e2eaa162901d5fb6221750882c4a))
* providers.&lt;client&gt;.prompt_file renders a prompt reference where the client reads one ([524653e](https://github.com/BeppeTemp/cartographer/commit/524653ec0d245408a5262c9b09bfe14baf24b51e)), closes [#1982](https://github.com/BeppeTemp/cartographer/issues/1982)
* Redact replaces secrets, hosts, addresses, paths, the account name, concept IDs and KB names with placeholders ([f9fef8a](https://github.com/BeppeTemp/cartographer/commit/f9fef8a2062943442a30d0c3f1465c8985008e04))
* register workspace hooks as .github/hooks/cartographer-&lt;name&gt;.json with the hook files beside it ([4ec6cf1](https://github.com/BeppeTemp/cartographer/commit/4ec6cf1e9458e2eaa162901d5fb6221750882c4a))
* remove the TUI dashboard; bare cartographer prints a short status and the usage ([daf23f1](https://github.com/BeppeTemp/cartographer/commit/daf23f1d18f47c2db51c83385195f1b59b085b79))
* service install and uninstall in WSL register and remove the keep-alive task ([bcd0460](https://github.com/BeppeTemp/cartographer/commit/bcd046087c190bbe4c4b216f37e7b06a1dba8b44))
* service install in WSL registers the keep-alive and runs it ([bcd0460](https://github.com/BeppeTemp/cartographer/commit/bcd046087c190bbe4c4b216f37e7b06a1dba8b44))
* status hints at the status icon on a client that has none ([5e215ed](https://github.com/BeppeTemp/cartographer/commit/5e215ed73a60283d372c65d6d16d3a413af0fda2))
* status reports an agent left out by `clients` as skipped with the reason `clients` ([bd7f586](https://github.com/BeppeTemp/cartographer/commit/bd7f5869d4c6faaa769cf3402125c8c7ae998eee)), closes [#1982](https://github.com/BeppeTemp/cartographer/issues/1982)
* sync and status say why a client received no MCP descriptor ([d810a8b](https://github.com/BeppeTemp/cartographer/commit/d810a8b673095454b38b722f7e221e5a59c63e4c)), closes [#1911](https://github.com/BeppeTemp/cartographer/issues/1911)
* the bound workspace's linked worktrees receive the same projection ([f6d4ea0](https://github.com/BeppeTemp/cartographer/commit/f6d4ea02d10d67198e07884854bc11b221c8b360)), closes [#1982](https://github.com/BeppeTemp/cartographer/issues/1982)
* the bundled feedback skill calls it and honours the operator's switch ([35ddb06](https://github.com/BeppeTemp/cartographer/commit/35ddb0658835dc2f946ab4c788ba815b77019858))
* the copilot provider covers GitHub Copilot in VS Code ([6352f2e](https://github.com/BeppeTemp/cartographer/commit/6352f2ee78b810e98707dca2c8bfedc4dc492255))
* the feedback package redacts a bug report ([f9fef8a](https://github.com/BeppeTemp/cartographer/commit/f9fef8a2062943442a30d0c3f1465c8985008e04))
* the help names Meridian, Compass and the Surveyor ([32cef7a](https://github.com/BeppeTemp/cartographer/commit/32cef7af777d64550bdc0f2d617b6ed0d5de1135))
* the internal-error prefix is one constant the server and the Surveyor share ([f91fd6d](https://github.com/BeppeTemp/cartographer/commit/f91fd6d6b87c3a47cdee4160bb6b10d06b11e9a9))
* the last disconnect and upgrade-repair look after a tray with no local service, and service uninstall keeps a tray a client uses ([5e215ed](https://github.com/BeppeTemp/cartographer/commit/5e215ed73a60283d372c65d6d16d3a413af0fda2))
* the served instructions name when to offer a report and honour the destination ([642dc12](https://github.com/BeppeTemp/cartographer/commit/642dc12b6af63366993300f808469df2b2687b0e))
* the status icon shows the client's server when no local service is installed ([181eb5e](https://github.com/BeppeTemp/cartographer/commit/181eb5e327f944a12523004e6c64490deb90dc7a))
* the tray probes the client's server_url with the client token and shows it read-only ([181eb5e](https://github.com/BeppeTemp/cartographer/commit/181eb5e327f944a12523004e6c64490deb90dc7a))
* workspace bind --worktrees is stored on the binding and git's linked worktrees are listed ([c057e38](https://github.com/BeppeTemp/cartographer/commit/c057e387a09f3080b7860b4f2e157b9181256de5)), closes [#1982](https://github.com/BeppeTemp/cartographer/issues/1982)

#### Bug Fixes

* -h is a success on every command, and the refusals say what to do ([338cbca](https://github.com/BeppeTemp/cartographer/commit/338cbcab9d6be75146e76027544544b9a4bd2f79)), closes [#2200](https://github.com/BeppeTemp/cartographer/issues/2200)
* a bad MCP descriptor is left out of sync_pull with an issue instead of failing the KB's pull ([da85d4d](https://github.com/BeppeTemp/cartographer/commit/da85d4dc5ace8f1f3b1727fa5e6e52bacf77a2a8)), closes [#2219](https://github.com/BeppeTemp/cartographer/issues/2219)
* a denied client lock and an admin-owned Windows task get their own handling ([df34b76](https://github.com/BeppeTemp/cartographer/commit/df34b763d9a07c89e963e657fef5380e87276a36)), closes [#1961](https://github.com/BeppeTemp/cartographer/issues/1961)
* a denied write skips its provider in sync, and three CLI messages say what to do ([f70f9dd](https://github.com/BeppeTemp/cartographer/commit/f70f9dd1f31723ef8880aa9d0f1c5a3085dfbc7f)), closes [#2242](https://github.com/BeppeTemp/cartographer/issues/2242)
* a health probe the OS refused is "not checked", not "healthy: false" ([5fbca68](https://github.com/BeppeTemp/cartographer/commit/5fbca68d427f959007bcd81d7425514f54a7fffc)), closes [#2165](https://github.com/BeppeTemp/cartographer/issues/2165)
* a linked worktree of a --worktrees binding resolves to the binding ([5ac3763](https://github.com/BeppeTemp/cartographer/commit/5ac37639f97221751f97b2a5eeec0d4a4ffb6efa)), closes [#2196](https://github.com/BeppeTemp/cartographer/issues/2196)
* a prune denied by permissions refuses the projection instead of failing the sync ([146b1f9](https://github.com/BeppeTemp/cartographer/commit/146b1f9c263f3506d69eb446068d72b8011366cb)), closes [#2178](https://github.com/BeppeTemp/cartographer/issues/2178)
* a rebuilt Surveyor state is seeded from the newest unit's revision ([eb4e0cc](https://github.com/BeppeTemp/cartographer/commit/eb4e0ccc24366895697053e05654ede618c1e022)), closes [#2188](https://github.com/BeppeTemp/cartographer/issues/2188)
* a refused prune keeps what remains of a projection and retries it ([341686e](https://github.com/BeppeTemp/cartographer/commit/341686e928289986cea2f2cc46f6acde34a8bedd)), closes [#2218](https://github.com/BeppeTemp/cartographer/issues/2218)
* a retried prune drops the created-ledger record of a hook already removed ([2962da8](https://github.com/BeppeTemp/cartographer/commit/2962da83ec32df4a2f378612d9812b9f720095a0)), closes [#2237](https://github.com/BeppeTemp/cartographer/issues/2237)
* a Surveyor unit asks for its index entry, so a curated-index map accepts it ([35f5911](https://github.com/BeppeTemp/cartographer/commit/35f591184786f2cf83a8dbc0ba0cc52f44c7fea3)), closes [#2139](https://github.com/BeppeTemp/cartographer/issues/2139)
* a Windows service install stops the old server first and refuses a silent listener ([a99ea0a](https://github.com/BeppeTemp/cartographer/commit/a99ea0a61e361387de4977f267c7973b8d067419)), closes [#2141](https://github.com/BeppeTemp/cartographer/issues/2141) [#2142](https://github.com/BeppeTemp/cartographer/issues/2142) [#2144](https://github.com/BeppeTemp/cartographer/issues/2144)
* address a routed server through its routed endpoint and ?kbs= ([10bc57a](https://github.com/BeppeTemp/cartographer/commit/10bc57a117758d590073c9b4219bdb7c4650e5e1)), closes [#2088](https://github.com/BeppeTemp/cartographer/issues/2088)
* align Antigravity hook diagnostics, usage scanning, derived rules fallback, and verified capabilities ([#2051](https://github.com/BeppeTemp/cartographer/issues/2051)) ([0675d71](https://github.com/BeppeTemp/cartographer/commit/0675d71664489b8dfebb9366fac7a5c77fbf90ec))
* an includeIf that sets no identity is not a per-folder identity ([fec98a1](https://github.com/BeppeTemp/cartographer/commit/fec98a1b6ce6086412c53fda6fbd1f4d0c98ad98)), closes [#1910](https://github.com/BeppeTemp/cartographer/issues/1910)
* an ingest unit whose third consecutive run wrote nothing is blocked ([2a15a4f](https://github.com/BeppeTemp/cartographer/commit/2a15a4fb1c01cee6c94b448070d585e83be7e1ed)), closes [#2174](https://github.com/BeppeTemp/cartographer/issues/2174)
* approve and mcp probe pull only the KB a per-KB client URL names ([d2bd184](https://github.com/BeppeTemp/cartographer/commit/d2bd184186165da4a9d6ff812981302a16f4127b)), closes [#2172](https://github.com/BeppeTemp/cartographer/issues/2172)
* audit verify explains a crash and the next start closes the open attempts ([d9d8680](https://github.com/BeppeTemp/cartographer/commit/d9d868095808db8a39c5647d144ff34e0c7c621f)), closes [#2193](https://github.com/BeppeTemp/cartographer/issues/2193)
* cartographer call sends initialize without _meta ([9f9486a](https://github.com/BeppeTemp/cartographer/commit/9f9486aadc460bc6e1c2a95eae7f8c0036071bc5)), closes [#2096](https://github.com/BeppeTemp/cartographer/issues/2096)
* connect checks its URL and token, saves its config first, and refuses what it cannot edit ([7cbe483](https://github.com/BeppeTemp/cartographer/commit/7cbe48361e80a9046291b09cb4c5f3d0e2c7a596)), closes [#2195](https://github.com/BeppeTemp/cartographer/issues/2195)
* connect records the WSL server owner when the skill sync is deferred ([52e6638](https://github.com/BeppeTemp/cartographer/commit/52e663896cfa9ac6ee29c7bf11733ce9f1eea2bb)), closes [#2143](https://github.com/BeppeTemp/cartographer/issues/2143)
* connect says why the WSL server owner was not recorded ([79dc2ba](https://github.com/BeppeTemp/cartographer/commit/79dc2bab84cca006ed721514a36c81901ae2e119)), closes [#2093](https://github.com/BeppeTemp/cartographer/issues/2093)
* connect's hints parse, --kb all names a refused token, and routed or kb-query URLs are handled ([b0b2f93](https://github.com/BeppeTemp/cartographer/commit/b0b2f9380c718bb143929e5c9f9446685e41a22b)), closes [#2217](https://github.com/BeppeTemp/cartographer/issues/2217)
* doctor reports a second cartographer on PATH and unknown config keys ([f91eba5](https://github.com/BeppeTemp/cartographer/commit/f91eba5511a07600bab1d842b7e6f0b6910b2acd)), closes [#2000](https://github.com/BeppeTemp/cartographer/issues/2000)
* format session-start bootstrap hook as protojson for Antigravity ([#1830](https://github.com/BeppeTemp/cartographer/issues/1830)) ([afebb38](https://github.com/BeppeTemp/cartographer/commit/afebb38ec2350d55b057083174d814ee80c3b43a)), closes [#1829](https://github.com/BeppeTemp/cartographer/issues/1829)
* four wrong messages and a no-op sync that rewrote codex config.toml ([7118938](https://github.com/BeppeTemp/cartographer/commit/71189382b09c315f86a4aa31ce420e92044aa8c9)), closes [#2134](https://github.com/BeppeTemp/cartographer/issues/2134)
* ignore a lockfile entry whose path leaves the client directory ([a728f08](https://github.com/BeppeTemp/cartographer/commit/a728f083c5849796d8bca2603443e3a81bed5e0d)), closes [#1824](https://github.com/BeppeTemp/cartographer/issues/1824)
* kb clone and doctor check that the remote accepts a push ([80b7136](https://github.com/BeppeTemp/cartographer/commit/80b7136cc9a9fa6f7bda4aef4bb8e5c73a9e5da6)), closes [#1999](https://github.com/BeppeTemp/cartographer/issues/1999)
* kb command errors name the KB, the server and the exit code ([5f1a718](https://github.com/BeppeTemp/cartographer/commit/5f1a718be9b0047b808cc8af79101e6ebe204a48)), closes [#2198](https://github.com/BeppeTemp/cartographer/issues/2198)
* keep this machine's paths out of a tracked instructions file ([8943f6c](https://github.com/BeppeTemp/cartographer/commit/8943f6c392ce416b95df3299cbe1e2a89f7c5860)), closes [#1897](https://github.com/BeppeTemp/cartographer/issues/1897)
* mcp exec accepts every client URL form, and every client entry names the same stable binary ([500ac66](https://github.com/BeppeTemp/cartographer/commit/500ac66403880e7a638e25c1e03043235f080359)), closes [#2149](https://github.com/BeppeTemp/cartographer/issues/2149) [#2152](https://github.com/BeppeTemp/cartographer/issues/2152)
* messages of approve --pending, connect and the Helm token refusal agree with the state ([788eebd](https://github.com/BeppeTemp/cartographer/commit/788eebd2ddb6c1d4e636f4e5ae8fa2af85e98caf)), closes [#2173](https://github.com/BeppeTemp/cartographer/issues/2173)
* one lock wait for sync, status shows a pending prune and approval, bind -h names --trust ([babb6bd](https://github.com/BeppeTemp/cartographer/commit/babb6bd13d7aab169f388f7c36576c04cd2e5e00)), closes [#2238](https://github.com/BeppeTemp/cartographer/issues/2238)
* one remedy per plugin state, list shows the active version, update repairs a modified store ([4a4aad7](https://github.com/BeppeTemp/cartographer/commit/4a4aad73d1a665cea237d3426dc67f156dcd4674)), closes [#2197](https://github.com/BeppeTemp/cartographer/issues/2197)
* open a client file without following a link instead of checking it first ([9ed55a8](https://github.com/BeppeTemp/cartographer/commit/9ed55a8a247ae153f4e39d07b12ebd43d5a9cf32)), closes [#1823](https://github.com/BeppeTemp/cartographer/issues/1823)
* plugin remove retires what the lock records when the tree is missing ([b2fa787](https://github.com/BeppeTemp/cartographer/commit/b2fa7871c98f581fbd46513d7bcf9b3ce0845ede)), closes [#2136](https://github.com/BeppeTemp/cartographer/issues/2136)
* read and write OpenCode's native mcp.servers shape ([#2056](https://github.com/BeppeTemp/cartographer/issues/2056)) ([77d56d3](https://github.com/BeppeTemp/cartographer/commit/77d56d3786af3eb93d77858ff72494ef36775bc8))
* read the hash of a write result from its first JSON object ([9702b9f](https://github.com/BeppeTemp/cartographer/commit/9702b9fd41020933c36bb155e314eae546cd2807)), closes [#2104](https://github.com/BeppeTemp/cartographer/issues/2104)
* refresh the tray's agent rows when the menu opens ([42f59c8](https://github.com/BeppeTemp/cartographer/commit/42f59c8512b50bc211b22efcc732819d33956cbd)), closes [#1871](https://github.com/BeppeTemp/cartographer/issues/1871)
* say why a plugin outside its version range is invalid ([39c9844](https://github.com/BeppeTemp/cartographer/commit/39c9844f5aa2db14adc082c7af9c7794a872696b)), closes [#2090](https://github.com/BeppeTemp/cartographer/issues/2090)
* say why a plugin provider receives no KB MCP descriptor ([b77b945](https://github.com/BeppeTemp/cartographer/commit/b77b9456573bb2104cce38de1e75cc29d15a2cc0)), closes [#2091](https://github.com/BeppeTemp/cartographer/issues/2091)
* service definitions are written and removed through safewrite ([b5a3ca6](https://github.com/BeppeTemp/cartographer/commit/b5a3ca6d78c46500d501a2fe35171c1528f50c51)), closes [#1849](https://github.com/BeppeTemp/cartographer/issues/1849)
* service install refuses a config the server cannot load, and the repair and sync messages tell the truth ([3fe70fc](https://github.com/BeppeTemp/cartographer/commit/3fe70fce9199805c383a9c1e373272ae8ae01044)), closes [#2221](https://github.com/BeppeTemp/cartographer/issues/2221)
* setup seeds the URL of the port the service listens on, and names a stable install for the status icon ([b6275db](https://github.com/BeppeTemp/cartographer/commit/b6275db5ea0522d34291ac9108e715933fc9a0cf)), closes [#2266](https://github.com/BeppeTemp/cartographer/issues/2266)
* setup states whether the status icon was installed, and a hand-run tray says it lasts as long as its terminal ([1a6420d](https://github.com/BeppeTemp/cartographer/commit/1a6420d4f49d57f647cb43d1b7d3aaedd519601f)), closes [#2260](https://github.com/BeppeTemp/cartographer/issues/2260)
* SIGTERM stops the macOS tray again ([1ee675d](https://github.com/BeppeTemp/cartographer/commit/1ee675df5238d059639d51184ceb7b8ac16c0389)), closes [#2031](https://github.com/BeppeTemp/cartographer/issues/2031)
* six messages say what is wrong and what to do ([4e46f27](https://github.com/BeppeTemp/cartographer/commit/4e46f2754984608355eac6f48f04e2aa284f6c3b)), closes [#2153](https://github.com/BeppeTemp/cartographer/issues/2153)
* status names an agent held for an unparsable frontmatter as held ([7620c3e](https://github.com/BeppeTemp/cartographer/commit/7620c3eaa88a235d52a1cc42bf6e2ed69a40788c)), closes [#1984](https://github.com/BeppeTemp/cartographer/issues/1984)
* status no longer reports a cli-mode plugin provider's instructions as modified after a sync ([fdff795](https://github.com/BeppeTemp/cartographer/commit/fdff795e97176f898f60a7eb186b909335e1f46c)), closes [#1846](https://github.com/BeppeTemp/cartographer/issues/1846)
* status says why a provider is out of sync ([7f06026](https://github.com/BeppeTemp/cartographer/commit/7f0602614b9fd216fcf7af94f5aa93beff8c6ce5)), closes [#2105](https://github.com/BeppeTemp/cartographer/issues/2105)
* sync exits 3 when the symlink guard refused a write ([c471da0](https://github.com/BeppeTemp/cartographer/commit/c471da0a07f7bb48cac24ff0fa6bf4b74008a950)), closes [#2099](https://github.com/BeppeTemp/cartographer/issues/2099)
* sync keeps OpenCode's flat MCP entry flat ([3c5363b](https://github.com/BeppeTemp/cartographer/commit/3c5363b4aa9f407ce9086ec374453002f5239a58)), closes [#2102](https://github.com/BeppeTemp/cartographer/issues/2102)
* sync names what is wrong instead of failing silently or misleading ([6132075](https://github.com/BeppeTemp/cartographer/commit/6132075b48db3f8a7f5f3ce195779d5a5e9e2401)), closes [#2199](https://github.com/BeppeTemp/cartographer/issues/2199)
* sync restores a hook registration that was removed ([6c1c063](https://github.com/BeppeTemp/cartographer/commit/6c1c063882c088190d20171703780b585025e2f2)), closes [#2101](https://github.com/BeppeTemp/cartographer/issues/2101)
* sync skips a bound workspace it cannot read instead of failing every provider ([e06f800](https://github.com/BeppeTemp/cartographer/commit/e06f80056a873e57cf1c8f311766299b9c942417)), closes [#2135](https://github.com/BeppeTemp/cartographer/issues/2135)
* sync skips a provider that is not registered and plugin remove works out of range ([5ba60f7](https://github.com/BeppeTemp/cartographer/commit/5ba60f74792f9618e5823ef5b9847e7510a601f2)), closes [#2089](https://github.com/BeppeTemp/cartographer/issues/2089)
* sync warns that a KB agent reaches Kiro with no tools ([6e4aaec](https://github.com/BeppeTemp/cartographer/commit/6e4aaec350709b0572a5ae8ce6a58535cb2c8e50)), closes [#1826](https://github.com/BeppeTemp/cartographer/issues/1826)
* the client prunes only lockfile entries local to a base dir the configuration owns ([21a65b2](https://github.com/BeppeTemp/cartographer/commit/21a65b2e18384ce7172535d127ed9a51f4653a6a))
* the feedback redactor matches KB names in any ASCII case ([441307c](https://github.com/BeppeTemp/cartographer/commit/441307ce7510487648c717cf8a5b0b3380cdfb0b)), closes [#1931](https://github.com/BeppeTemp/cartographer/issues/1931)
* the first-push refusal hint infers an identity refusal like the sync does ([6252227](https://github.com/BeppeTemp/cartographer/commit/62522271160bed978608b819354ff1eef16aeaad)), closes [#2158](https://github.com/BeppeTemp/cartographer/issues/2158)
* the global git identity is read from the XDG config file too ([dbd6b92](https://github.com/BeppeTemp/cartographer/commit/dbd6b92554b9b64448329c39a3618069cdaa8731))
* the macOS tray applies every polled snapshot, even one emitted before the run loop ([39c869d](https://github.com/BeppeTemp/cartographer/commit/39c869d30399ab870276075a7769ca48d951be3a)), closes [#2183](https://github.com/BeppeTemp/cartographer/issues/2183)
* the OpenCode hook plugin is written to .opencode/plugins/ in workspace scope ([2405612](https://github.com/BeppeTemp/cartographer/commit/2405612a38b2eb6e40607dc9343e973f42923a69)), closes [#1827](https://github.com/BeppeTemp/cartographer/issues/1827)
* the sandboxed-HOME refusal names the command it refused ([bf73562](https://github.com/BeppeTemp/cartographer/commit/bf735620f7c6c40da3178ad089cab7b286061c89))
* the Surveyor reads the first JSON value of a tool result, not the whole text ([db638d2](https://github.com/BeppeTemp/cartographer/commit/db638d289cc7638ad3d97aa36f030caaaa904333)), closes [#2148](https://github.com/BeppeTemp/cartographer/issues/2148)
* the Surveyor's poll links each unit to its plan, and names the check that refused one ([6b6e97f](https://github.com/BeppeTemp/cartographer/commit/6b6e97f71296692aec3966d0bd5c6f712af33d65)), closes [#2137](https://github.com/BeppeTemp/cartographer/issues/2137)
* the system poll retries its cursor patch while it holds the lease ([0dc9829](https://github.com/BeppeTemp/cartographer/commit/0dc982907a6f4f785720da9b39809be010c7f84e)), closes [#2188](https://github.com/BeppeTemp/cartographer/issues/2188)
* the token is sent only to a URL whose /health answers as a Cartographer server ([5043daf](https://github.com/BeppeTemp/cartographer/commit/5043daf6d9e51137507cc5ff58704fa17f748060))
* the tray shows Stopped only after consecutive failed probes ([f7f1ac7](https://github.com/BeppeTemp/cartographer/commit/f7f1ac77683c142d1f5932e0d244bec5daf3a970)), closes [#2236](https://github.com/BeppeTemp/cartographer/issues/2236)
* the tray tells drift, a pending approval and no access apart ([068815a](https://github.com/BeppeTemp/cartographer/commit/068815ad77252a8d7be971cad6d365a631fd4309)), closes [#2216](https://github.com/BeppeTemp/cartographer/issues/2216)
* the tray's status colours are readable on the light macOS menu ([2a4fdd7](https://github.com/BeppeTemp/cartographer/commit/2a4fdd723de99cf681d58888d8a6e49fd6d66e5b)), closes [#1871](https://github.com/BeppeTemp/cartographer/issues/1871)
* the Windows install reads the live task DACL, a refused install changes nothing, status follows the installed config ([18a9469](https://github.com/BeppeTemp/cartographer/commit/18a9469882758d9e114d2b7a3c6ee548fe210c81)), closes [#2179](https://github.com/BeppeTemp/cartographer/issues/2179)
* upgrade-repair re-registers the launchd job when the in-place restart does not serve ([aa9c86c](https://github.com/BeppeTemp/cartographer/commit/aa9c86c52ac357242e55c7978d7542b7f6dcb1af)), closes [#2177](https://github.com/BeppeTemp/cartographer/issues/2177)
* upgrade-repair replaces a service running another build of the same version ([a01cf0c](https://github.com/BeppeTemp/cartographer/commit/a01cf0c3d7244e047e6649702acf21a7ce00db44)), closes [#2140](https://github.com/BeppeTemp/cartographer/issues/2140)
* workspace bind on the home directory warns that the KB reaches every session ([d054ef3](https://github.com/BeppeTemp/cartographer/commit/d054ef35224812c0eb6381b3524787ed9472250c)), closes [#1825](https://github.com/BeppeTemp/cartographer/issues/1825)


### Server & KB

#### Features

* components[] in the settings schema, the example file and the deployment docs ([23e0585](https://github.com/BeppeTemp/cartographer/commit/23e0585c595ecde438510b0dd816bbd82f22c114))
* a key file added to credentials_dir loads without a restart ([034b1a1](https://github.com/BeppeTemp/cartographer/commit/034b1a1d94b8bd9270be1cce7330aab62b48e592))
* cartographer kb attach gives a --no-remote KB a remote ([abf686e](https://github.com/BeppeTemp/cartographer/commit/abf686eba32ec5dacb97da0497d7195c46a87668))
* generate an OKF documentation KB from docs/ ([d69323d](https://github.com/BeppeTemp/cartographer/commit/d69323d48d30128aa9b12fe2760c6bc233dccb6d))
* kb attach adds a remote to a KB created with --no-remote, checks it and pushes without force, or leaves the KB as it was ([abf686e](https://github.com/BeppeTemp/cartographer/commit/abf686eba32ec5dacb97da0497d7195c46a87668)), closes [#1821](https://github.com/BeppeTemp/cartographer/issues/1821)
* link the generated documentation KB and gate it in the build ([0f5a0ad](https://github.com/BeppeTemp/cartographer/commit/0f5a0ad338cc5dd517088b249be2475b7942038b))
* the concept moves recorded in the git history, bounded and cached ([06d1df2](https://github.com/BeppeTemp/cartographer/commit/06d1df26589727eb677299384886c074d5c6c08f)), closes [#1822](https://github.com/BeppeTemp/cartographer/issues/1822)
* the link graph can be projected into weighted community clusters ([ec6304d](https://github.com/BeppeTemp/cartographer/commit/ec6304d2f3a358fabb013376a2abdf5022ab789a))

#### Bug Fixes

* a concept read on Windows retries a sharing violation ([57651e0](https://github.com/BeppeTemp/cartographer/commit/57651e01531cf80cb17df748ab037c4ae2b8479b)), closes [#2077](https://github.com/BeppeTemp/cartographer/issues/2077)
* a declined push is called an identity refusal only when the remote names the identity ([c1c5013](https://github.com/BeppeTemp/cartographer/commit/c1c50138a02fcf24d109129cbf632a171bb7809e)), closes [#2151](https://github.com/BeppeTemp/cartographer/issues/2151)
* a push the remote refuses for good fails at once, and server commits ignore the user's git config ([ef35ec2](https://github.com/BeppeTemp/cartographer/commit/ef35ec239276116dfae0b737cd4505e1fa54be49)), closes [#1965](https://github.com/BeppeTemp/cartographer/issues/1965)
* a refused write leaves no git object behind ([98119ff](https://github.com/BeppeTemp/cartographer/commit/98119ffd5b2384b2c6a7a48e27a2849ed17e334b)), closes [#2186](https://github.com/BeppeTemp/cartographer/issues/2186)
* a transient read error no longer drops a concept from the graph ([4678342](https://github.com/BeppeTemp/cartographer/commit/467834205da417c6cd9d4565e5a6950ba6741a62)), closes [#2016](https://github.com/BeppeTemp/cartographer/issues/2016)
* a write whose commit fails fails the call and restores the tree ([fc03482](https://github.com/BeppeTemp/cartographer/commit/fc034823d6026fded84553781b2c0f19154e8379)), closes [#2190](https://github.com/BeppeTemp/cartographer/issues/2190)
* asset_list skips symlinks, asset errors carry no server path ([0f5f87e](https://github.com/BeppeTemp/cartographer/commit/0f5f87eeb827f28a2c88ed27eea71246a89f37df)), closes [#2191](https://github.com/BeppeTemp/cartographer/issues/2191)
* clear a leftover index.lock at server start and name a later one ([db08c94](https://github.com/BeppeTemp/cartographer/commit/db08c944a8b1c27bb510d554fd011add0841ac9b)), closes [#1997](https://github.com/BeppeTemp/cartographer/issues/1997)
* fail a push refused for its credentials at once instead of retrying it ([2f2d97c](https://github.com/BeppeTemp/cartographer/commit/2f2d97c0bed09f9cee02fdabdb860db704b5c643)), closes [#1996](https://github.com/BeppeTemp/cartographer/issues/1996)
* FlushPush no longer returns while a write signalled mid-push is unpushed ([f8157af](https://github.com/BeppeTemp/cartographer/commit/f8157af9626479a85178d08ad27caeb7b598dedc)), closes [#1856](https://github.com/BeppeTemp/cartographer/issues/1856)
* git failures never carry the credentials of any remote of the clone ([e724a20](https://github.com/BeppeTemp/cartographer/commit/e724a2049642dec6a89720e5a4af75ace2c78902))
* kb create --remote refuses a remote that carries a credential ([b7cc122](https://github.com/BeppeTemp/cartographer/commit/b7cc122cbd17dcf4921e42ea5176a1d6e1fb7fa9)), closes [#1851](https://github.com/BeppeTemp/cartographer/issues/1851)
* remote output quoted in an error or a sync status is sanitized and bounded ([2ed83f1](https://github.com/BeppeTemp/cartographer/commit/2ed83f137b2f61d910f7b2922a4834c338cd5af4))
* search excerpts are cut in Go from a bounded prefix and stop with the request ([c2205c9](https://github.com/BeppeTemp/cartographer/commit/c2205c9458a97748a035494eb49e5ebccb08b593)), closes [#2189](https://github.com/BeppeTemp/cartographer/issues/2189)
* sync_status stops reporting no_remote once the clone has an origin ([abf686e](https://github.com/BeppeTemp/cartographer/commit/abf686eba32ec5dacb97da0497d7195c46a87668))
* the async push tests wait for a push as long as a loaded host needs ([cd38a51](https://github.com/BeppeTemp/cartographer/commit/cd38a519baa2a5e0f1bcd0fb6b53df78c14ef336)), closes [#2212](https://github.com/BeppeTemp/cartographer/issues/2212)


### General

#### Features

* a branding spec with a logo, a favicon and one accent, and safe SVG rules ([295b191](https://github.com/BeppeTemp/cartographer/commit/295b191afa5dc57aa713d8514f7c7027c96a29c7))
* a connector harness for plugin test, and the connector guide ([f45b8ba](https://github.com/BeppeTemp/cartographer/commit/f45b8babd8f97872d640d9af418576f14ae00986))
* a dedicated Surveyor container image ([#1483](https://github.com/BeppeTemp/cartographer/issues/1483)) ([fe6a7d9](https://github.com/BeppeTemp/cartographer/commit/fe6a7d92c370dda71a8daa3253c445974f02b811))
* a Helm chart for the Cartographer server ([#1486](https://github.com/BeppeTemp/cartographer/issues/1486)) ([6f8f4f9](https://github.com/BeppeTemp/cartographer/commit/6f8f4f987c5e1c8140c3fbf58a9310591fbca23f))
* a plugin can carry the Atlas branding as data ([33b3eec](https://github.com/BeppeTemp/cartographer/commit/33b3eec2744e27b3cfc3271bd314f2796ea2f162))
* a recipe folder with instructions.md alone is a Starlark recipe that surveyor.star registers ([215fd4a](https://github.com/BeppeTemp/cartographer/commit/215fd4a73cd6344db732678ef30e646e81b51b72))
* a recipe supplies the content of changed entries with fetch ([6e6ab50](https://github.com/BeppeTemp/cartographer/commit/6e6ab5063f795b89364723300d29c9c18ad944fe))
* a recorded replay for http.request and the scenario reader of plugin test ([c838ad2](https://github.com/BeppeTemp/cartographer/commit/c838ad24ac292552de24cf1bc970d2f658b760cc))
* a reference lister that reports verdicts, not metrics ([#1435](https://github.com/BeppeTemp/cartographer/issues/1435)) ([2048426](https://github.com/BeppeTemp/cartographer/commit/2048426f6255a2602c256d8e778948f055f07b21))
* a repair task kind with no model, and the tasks a heartbeat declares ([0a3ba84](https://github.com/BeppeTemp/cartographer/commit/0a3ba844c72a11d9a9bc9cd427a1916b06adeeee))
* a Starlark runtime for Surveyor recipes ([1059894](https://github.com/BeppeTemp/cartographer/commit/10598943a59a80f7d055a21c47d5c1e7c34b5703))
* a Surveyor reports each finished run and the tokens it spent ([00867d4](https://github.com/BeppeTemp/cartographer/commit/00867d47a3f6da557158a79ea6ec7a6472bbee72))
* a task kind can take no model ([0a3ba84](https://github.com/BeppeTemp/cartographer/commit/0a3ba844c72a11d9a9bc9cd427a1916b06adeeee))
* **approve:** approve --sync runs a sync right after the approval ([d5a3d75](https://github.com/BeppeTemp/cartographer/commit/d5a3d75f545500a568f6695f674ab06bfd4a8cd0)), closes [#1911](https://github.com/BeppeTemp/cartographer/issues/1911)
* cartographer worker subcommand, start-up checks and per-profile budget ([#1400](https://github.com/BeppeTemp/cartographer/issues/1400)) ([ab552f6](https://github.com/BeppeTemp/cartographer/commit/ab552f60deada46431eaac95061aa22d45a8f50e))
* conformance checks for plugin test, and an example recipe ([b1a6247](https://github.com/BeppeTemp/cartographer/commit/b1a624798bb816083a6880f32336ab4bf3653c56))
* connectors shipped by a pinned plugin ([433052e](https://github.com/BeppeTemp/cartographer/commit/433052e21386ee9f6ffc575f04c61dcfed068c47))
* connectors/ surveyor family loaded from a pinned plugin ([433052e](https://github.com/BeppeTemp/cartographer/commit/433052e21386ee9f6ffc575f04c61dcfed068c47))
* context, output and timeout limits for the worker loop ([#1434](https://github.com/BeppeTemp/cartographer/issues/1434)) ([d80fca5](https://github.com/BeppeTemp/cartographer/commit/d80fca54be4a80a444c1a8b50389921addafecca))
* **docs:** the deployment and plugins films draw concepts, not terminal output ([da397bc](https://github.com/BeppeTemp/cartographer/commit/da397bc12253d4920765d643ad77287b37507e0d))
* exec protocol v2 replaces v1: check, list, delete lines, check absorbs the preflight ([3aefcba](https://github.com/BeppeTemp/cartographer/commit/3aefcba2e78dbe34d39012f0aecd37fe8adf1b8c))
* exec protocol v2 with check, list and a delete signal ([3aefcba](https://github.com/BeppeTemp/cartographer/commit/3aefcba2e78dbe34d39012f0aecd37fe8adf1b8c))
* exec recipes and protocol v1 for the worker ([#1429](https://github.com/BeppeTemp/cartographer/issues/1429)) ([bcec271](https://github.com/BeppeTemp/cartographer/commit/bcec271ecbb0cda3c65ea137d490e3ebb24f5665))
* exec recipes shipped by a pinned plugin ([ba03747](https://github.com/BeppeTemp/cartographer/commit/ba03747ade4a9d9eefd039bbcac68f533f3e4916))
* inline content travels with the unit as an asset ([#1431](https://github.com/BeppeTemp/cartographer/issues/1431)) ([b25af7a](https://github.com/BeppeTemp/cartographer/commit/b25af7a1fe2f34699440c0248f531be18f01e87b))
* **main:** cartographer docs reads the installed version's documentation ([743126b](https://github.com/BeppeTemp/cartographer/commit/743126b35652af37699dcec4f36bf8fbe0f9d2f3))
* **main:** embed the docs of the build and run the read tools over them in-process ([6797cb1](https://github.com/BeppeTemp/cartographer/commit/6797cb19e87c36cd08373119c0ef3015b917b5e3))
* **main:** the cartographer-docs skill, and a slimmer cartographer-ops ([8827314](https://github.com/BeppeTemp/cartographer/commit/8827314c87b1c2a3d954bfd8c40c6f0429260433))
* **main:** the feedback.destination setting and its kb_status and sync_pull fields ([642dc12](https://github.com/BeppeTemp/cartographer/commit/642dc12b6af63366993300f808469df2b2687b0e))
* **main:** the Surveyor records tool errors and contract mismatches as report candidates ([f91fd6d](https://github.com/BeppeTemp/cartographer/commit/f91fd6d6b87c3a47cdee4160bb6b10d06b11e9a9))
* manifest schema 2 with component sides and sdk levels ([b2ed04c](https://github.com/BeppeTemp/cartographer/commit/b2ed04c20f7721ccbf1e1140d97fc083632aaa8f))
* MCP connectors and the feed cursor fields of a Source ([#1419](https://github.com/BeppeTemp/cartographer/issues/1419)) ([d1e9f25](https://github.com/BeppeTemp/cartographer/commit/d1e9f25709a35bd31c1da70b1454a10a0df506b4))
* namespaced recipe and connector names, operator-local names unchanged ([130d069](https://github.com/BeppeTemp/cartographer/commit/130d069a1f61ac75fc5d48796381816fb92f02ab))
* plugin new scaffolds a schema 2 manifest ([b2ed04c](https://github.com/BeppeTemp/cartographer/commit/b2ed04c20f7721ccbf1e1140d97fc083632aaa8f))
* plugin test runs connectors against calls in tests/&lt;name&gt;.yaml, with --connector to pick one ([f45b8ba](https://github.com/BeppeTemp/cartographer/commit/f45b8babd8f97872d640d9af418576f14ae00986))
* plugin test runs recipes against recorded fixtures ([6ed9987](https://github.com/BeppeTemp/cartographer/commit/6ed99879c0234260e7926b89a73140dda9cf9f3e))
* plugin test runs the steps of a recipe's scenario, a Starlark one offline and an exec one announced, with the scenario's env values set for the run ([6ed9987](https://github.com/BeppeTemp/cartographer/commit/6ed99879c0234260e7926b89a73140dda9cf9f3e))
* **plugin:** a top-level tests/ folder of a schema 2 plugin is neither stored nor digested ([ee2cdc9](https://github.com/BeppeTemp/cartographer/commit/ee2cdc95fdb08605625a5d2ee56db8f191743e89))
* private-network hosts need a manifest declaration and a Surveyor grant ([36935a0](https://github.com/BeppeTemp/cartographer/commit/36935a0c9555ad6662fc67459de187d13282a55c))
* prompt task kind for the worker ([#1416](https://github.com/BeppeTemp/cartographer/issues/1416)) ([e026dd7](https://github.com/BeppeTemp/cartographer/commit/e026dd77e2f99abef1a747c1c1efc792ab9138d9))
* publish the Helm chart with each release and candidate ([#1489](https://github.com/BeppeTemp/cartographer/issues/1489)) ([0af7cdb](https://github.com/BeppeTemp/cartographer/commit/0af7cdbbdd6a3db73497b815d550fefed028d7e6))
* recipe() in surveyor.star with http, env, log and settings, and no files or kb ([1059894](https://github.com/BeppeTemp/cartographer/commit/10598943a59a80f7d055a21c47d5c1e7c34b5703))
* recipes and connectors named &lt;plugin&gt;/&lt;name&gt; ([130d069](https://github.com/BeppeTemp/cartographer/commit/130d069a1f61ac75fc5d48796381816fb92f02ab))
* recipes describe themselves with spec and take typed settings ([4505ccc](https://github.com/BeppeTemp/cartographer/commit/4505ccc06d155c6c5a834009f27b3b094f583b1e))
* recipes/ surveyor family loaded from a pinned plugin ([ba03747](https://github.com/BeppeTemp/cartographer/commit/ba03747ade4a9d9eefd039bbcac68f533f3e4916))
* recipetest reads tests/&lt;name&gt;.yaml, and surveyor.PluginPoints builds a plugin's recipes from a folder the way a pinned one is built ([c838ad2](https://github.com/BeppeTemp/cartographer/commit/c838ad24ac292552de24cf1bc970d2f658b760cc))
* recipetest.Checks, run after the steps of every recipe, one line per check as pass, fail or skip ([b1a6247](https://github.com/BeppeTemp/cartographer/commit/b1a624798bb816083a6880f32336ab4bf3653c56))
* rename the worker to Surveyor (cartographer surveyor) ([#1477](https://github.com/BeppeTemp/cartographer/issues/1477)) ([878a7ca](https://github.com/BeppeTemp/cartographer/commit/878a7ca11e38195d3cc26c82c926f2455973dc90))
* roles/ and presets/ server families and role expansion in auth.roles ([99dd0b8](https://github.com/BeppeTemp/cartographer/commit/99dd0b8991a6ab14222756da9ec19dfd3865f0b1))
* schema 2 manifest, sdk levels and a version floor; schema 1 is read unchanged ([b2ed04c](https://github.com/BeppeTemp/cartographer/commit/b2ed04c20f7721ccbf1e1140d97fc083632aaa8f))
* server roles as approved data, and presets validated at load ([99dd0b8](https://github.com/BeppeTemp/cartographer/commit/99dd0b8991a6ab14222756da9ec19dfd3865f0b1))
* source authoring, the worker source test command and a bundled skill ([#1433](https://github.com/BeppeTemp/cartographer/issues/1433)) ([36a72da](https://github.com/BeppeTemp/cartographer/commit/36a72da62ac2bcc0a193feba4779d4ced6b6c435))
* spec verb, recipes.&lt;name&gt;.settings and their type check in source test ([4505ccc](https://github.com/BeppeTemp/cartographer/commit/4505ccc06d155c6c5a834009f27b3b094f583b1e))
* starcore.Replay answers http.request from recorded exchanges, running the checks that precede the network and never resolving or dialing, so the private-address refusal and the net_private grant are not exercised ([c838ad2](https://github.com/BeppeTemp/cartographer/commit/c838ad24ac292552de24cf1bc970d2f658b760cc))
* Starlark recipes ([215fd4a](https://github.com/BeppeTemp/cartographer/commit/215fd4a73cd6344db732678ef30e646e81b51b72))
* State takes any configuration entry, Store can be read-only, plugin vendor fills a pinned store ([f746a52](https://github.com/BeppeTemp/cartographer/commit/f746a52fc7c12a20a7243b35e6b04c1717a1062f))
* state without the client config, a read-only store and plugin vendor ([f746a52](https://github.com/BeppeTemp/cartographer/commit/f746a52fc7c12a20a7243b35e6b04c1717a1062f))
* Surveyors in the Helm chart ([#1488](https://github.com/BeppeTemp/cartographer/issues/1488)) ([f6a80ab](https://github.com/BeppeTemp/cartographer/commit/f6a80ab73622a91d6590493a7bed57bb7227e9ba))
* synthesis hypothesis shape, write guard and candidate selection ([#1418](https://github.com/BeppeTemp/cartographer/issues/1418)) ([6625fdc](https://github.com/BeppeTemp/cartographer/commit/6625fdc3e6d4173f2cbd051548fd534dccf97bda))
* synthesis task proposes hypotheses and gaps ([#1424](https://github.com/BeppeTemp/cartographer/issues/1424)) ([6639e2f](https://github.com/BeppeTemp/cartographer/commit/6639e2fabd33c35fc64405c0e9644d367d634753))
* system sources observed through read-only snapshot listers ([#1432](https://github.com/BeppeTemp/cartographer/issues/1432)) ([45aeb75](https://github.com/BeppeTemp/cartographer/commit/45aeb7554f07045e923a254d1d48bf608117ed3f))
* the branding accent is verified for contrast and derived per theme ([a833906](https://github.com/BeppeTemp/cartographer/commit/a8339062ef7763dd58a05f2218e864e533a0f8c1))
* the fetch verb stages content for new units in the poll ([6e6ab50](https://github.com/BeppeTemp/cartographer/commit/6e6ab5063f795b89364723300d29c9c18ad944fe))
* the git-docs recipe, the recipes and git.allow_hosts keys, and git reads for the unit executor ([#1423](https://github.com/BeppeTemp/cartographer/issues/1423)) ([e68c980](https://github.com/BeppeTemp/cartographer/commit/e68c9808c525ef45109deca12f51e260cfcfa1e3))
* the poll task, http-pages and the connector wiring for the unit executor ([#1430](https://github.com/BeppeTemp/cartographer/issues/1430)) ([79b1081](https://github.com/BeppeTemp/cartographer/commit/79b1081628a6ecf5ec6a8d9f2adbb1135eef8e92))
* the repair task calls kb_repair auto per KB ([0a3ba84](https://github.com/BeppeTemp/cartographer/commit/0a3ba844c72a11d9a9bc9cd427a1916b06adeeee))
* the Surveyor config builds Starlark recipes from the pinned plugins and the poll, ingest and source test read them like exec recipes ([215fd4a](https://github.com/BeppeTemp/cartographer/commit/215fd4a73cd6344db732678ef30e646e81b51b72))
* the tree reader and the preview work by component side ([ee2cdc9](https://github.com/BeppeTemp/cartographer/commit/ee2cdc95fdb08605625a5d2ee56db8f191743e89))
* the worker beats, reports its settings and reads the idle signal ([#1421](https://github.com/BeppeTemp/cartographer/issues/1421)) ([518b351](https://github.com/BeppeTemp/cartographer/commit/518b35115dfc1632100581a1d96d096918ea9ec9))
* the worker executes ingest units from the queue ([#1417](https://github.com/BeppeTemp/cartographer/issues/1417)) ([757b6ef](https://github.com/BeppeTemp/cartographer/commit/757b6ef29c859d78b113244497255215d6a5415b))
* the worker runs the doctor in its perimeter ([#1414](https://github.com/BeppeTemp/cartographer/issues/1414)) ([8ff5da4](https://github.com/BeppeTemp/cartographer/commit/8ff5da48b57d5d3ef2b4e943fad16c0a6b78270b))
* the worker's doctor repairs and works one review item at a time ([#1436](https://github.com/BeppeTemp/cartographer/issues/1436)) ([8bc9a4f](https://github.com/BeppeTemp/cartographer/commit/8bc9a4f7bb8855f489ec00e91aea4683a17d2554))
* the worker's doctor takes turns between rules and logs what did not land ([#1437](https://github.com/BeppeTemp/cartographer/issues/1437)) ([3e4db8e](https://github.com/BeppeTemp/cartographer/commit/3e4db8e397ceea75fcba9ea5dac9d5532f072ace))
* worker allowlist and bounded agent loop ([#1393](https://github.com/BeppeTemp/cartographer/issues/1393)) ([ca4cbd3](https://github.com/BeppeTemp/cartographer/commit/ca4cbd3d6df54911454ced5aa18f446d1c84e8a7))
* worker Anthropic and OpenAI-compatible model clients ([#1385](https://github.com/BeppeTemp/cartographer/issues/1385)) ([f73be54](https://github.com/BeppeTemp/cartographer/commit/f73be54c7acfd6f97284ea75ef574935ce3ebab2))
* worker config loader, key table and task-kind registry ([#1397](https://github.com/BeppeTemp/cartographer/issues/1397)) ([df2272a](https://github.com/BeppeTemp/cartographer/commit/df2272a0cb899e7229af420534fe560817fcc84b))
* worker model client foundation: MCP tool listing and the shared model transport ([#1382](https://github.com/BeppeTemp/cartographer/issues/1382)) ([5f755f5](https://github.com/BeppeTemp/cartographer/commit/5f755f594516853c0041edb72147688299eb518a))
* worker runner, shutdown, packaging and the D704 exception ([#1401](https://github.com/BeppeTemp/cartographer/issues/1401)) ([387c9db](https://github.com/BeppeTemp/cartographer/commit/387c9db2618fb10432f613e8fb9a6345b4ecb650))

#### Bug Fixes

* a personal install commits with the user's git identity, never local-admin ([3296e5b](https://github.com/BeppeTemp/cartographer/commit/3296e5b8e884084958fa6f07dcbb04b4937df440)), closes [#1960](https://github.com/BeppeTemp/cartographer/issues/1960)
* a token that expired while configured does not stop the start ([8b79cd7](https://github.com/BeppeTemp/cartographer/commit/8b79cd78bc21ab2e7d71d5fe591509024bbb2c12)), closes [#2098](https://github.com/BeppeTemp/cartographer/issues/2098)
* an exec recipe cancelled before its script starts returns the cancel ([bf21c4c](https://github.com/BeppeTemp/cartographer/commit/bf21c4ca94d03ff66ef0efff541f98d2ec41e263)), closes [#1904](https://github.com/BeppeTemp/cartographer/issues/1904) [#1883](https://github.com/BeppeTemp/cartographer/issues/1883)
* audit checkpoint takes the segment's timestamp range, not first/last ([0cbd3d5](https://github.com/BeppeTemp/cartographer/commit/0cbd3d5b45ed97e1ced00f53bd0206776d6a82b1)), closes [#1878](https://github.com/BeppeTemp/cartographer/issues/1878)
* **docs:** leave test helpers and generators out of the code map ([c597d4b](https://github.com/BeppeTemp/cartographer/commit/c597d4b2ceb9fd2f35533e8155309867445fde94)), closes [#1918](https://github.com/BeppeTemp/cartographer/issues/1918)
* **docs:** sync.md says when instructions.md moves the instructions hash ([fbe8ecf](https://github.com/BeppeTemp/cartographer/commit/fbe8ecfdcd3b9ad0ed087a6cc62b5d30ff8e5680)), closes [#2264](https://github.com/BeppeTemp/cartographer/issues/2264)
* **docs:** the 0.29 audit findings on sync, connect, service install and the upgrade notes ([9e1694e](https://github.com/BeppeTemp/cartographer/commit/9e1694e26663844142e0e5cc79d5be51569544bf)), closes [#2235](https://github.com/BeppeTemp/cartographer/issues/2235)
* **docs:** the 0.29 docs, upgrade notes and gate message follow the candidate fixes ([16a8f60](https://github.com/BeppeTemp/cartographer/commit/16a8f6026155f3683a54889d250ddf55830292c6)), closes [#2215](https://github.com/BeppeTemp/cartographer/issues/2215)
* **docs:** the 0.29 upgrade notes name the removed sync_apply and the bare-command change ([61e2c2a](https://github.com/BeppeTemp/cartographer/commit/61e2c2aaa5f15fdd65f40070c6ddabb14281f46d)), closes [#2171](https://github.com/BeppeTemp/cartographer/issues/2171)
* **docs:** the tray's Stopped rule and two 0.29 upgrade notes ([ad44477](https://github.com/BeppeTemp/cartographer/commit/ad444777db5d2a64b30f0c4bcb9c7615bfeb4506)), closes [#2251](https://github.com/BeppeTemp/cartographer/issues/2251)
* EventsAfter reads again when the active file is missing mid-rotation ([95c1ecd](https://github.com/BeppeTemp/cartographer/commit/95c1ecd4bad4a3e75fa5b1cf923a8d76a5a65101)), closes [#2007](https://github.com/BeppeTemp/cartographer/issues/2007)
* feedback redaction covers dash-joined and encoded path forms ([e133620](https://github.com/BeppeTemp/cartographer/commit/e133620d8c25865cc9d7d2e4b5192c3ac9d1e0e0)), closes [#2097](https://github.com/BeppeTemp/cartographer/issues/2097)
* hosted-check polls with back-off and waits out an exhausted API quota ([d9a6d1c](https://github.com/BeppeTemp/cartographer/commit/d9a6d1c557cf905529ba1e3f34dafdb2166956eb)), closes [#1969](https://github.com/BeppeTemp/cartographer/issues/1969)
* keep the ssh probe out of the fetch deadline and scale git deadlines in cmd tests ([f0fc924](https://github.com/BeppeTemp/cartographer/commit/f0fc924eabf3dc70a722b208c2de742a6e67d5fc)), closes [#1870](https://github.com/BeppeTemp/cartographer/issues/1870) [#1867](https://github.com/BeppeTemp/cartographer/issues/1867)
* make ready AFTER= skips a predecessor that has already landed ([a9113e0](https://github.com/BeppeTemp/cartographer/commit/a9113e0e02abd7a63b4b71c9b7962474aad3fb64)), closes [#1913](https://github.com/BeppeTemp/cartographer/issues/1913)
* make TestSurveyorBeatEndToEnd independent of heartbeat timing ([d8e2ac5](https://github.com/BeppeTemp/cartographer/commit/d8e2ac560e56b92db927d27c4286c71285d326b6)), closes [#1972](https://github.com/BeppeTemp/cartographer/issues/1972)
* report a busy port and a foreign listener instead of healthy ([914855f](https://github.com/BeppeTemp/cartographer/commit/914855fc53fe8a8f1f181a771c59e272daed4184)), closes [#1998](https://github.com/BeppeTemp/cartographer/issues/1998)
* starcore/startest is not in the binary for the CI filters ([1059894](https://github.com/BeppeTemp/cartographer/commit/10598943a59a80f7d055a21c47d5c1e7c34b5703))
* surveyor source test loads the pinned plugin recipes ([e39bd74](https://github.com/BeppeTemp/cartographer/commit/e39bd74511fadc49b2922900f45c0769558e6a11)), closes [#2100](https://github.com/BeppeTemp/cartographer/issues/2100)
* the audit sink tests no longer depend on the speed of an fsync ([febf344](https://github.com/BeppeTemp/cartographer/commit/febf344bdb29bcb0eb87510e4899728ef694b6f4)), closes [#1992](https://github.com/BeppeTemp/cartographer/issues/1992)
* the code map leaves out the private packages of a package, and the AGENTS.md command list is shortened to keep its budget ([1059894](https://github.com/BeppeTemp/cartographer/commit/10598943a59a80f7d055a21c47d5c1e7c34b5703))
* the lander follows a pending decision whose change already landed ([4c05207](https://github.com/BeppeTemp/cartographer/commit/4c05207af2c13e974531b7eb1635b1fb31f6c06e)), closes [#1914](https://github.com/BeppeTemp/cartographer/issues/1914) [#1872](https://github.com/BeppeTemp/cartographer/issues/1872)
* the sink await test waits for its tailer before the temp dir is removed ([fa31cdd](https://github.com/BeppeTemp/cartographer/commit/fa31cddf95791f2fb070772a2ced275c709452d6))
* the Windows tray tells the user where its icon is ([7da8f99](https://github.com/BeppeTemp/cartographer/commit/7da8f99ad504b7f9be5537cf37882af56aaf8749)), closes [#1946](https://github.com/BeppeTemp/cartographer/issues/1946)


### Performance Improvements

* **atlas:** the Atlas server stops redoing whole-KB work on every load ([30724bc](https://github.com/BeppeTemp/cartographer/commit/30724bc8e82f19c8dd5dae5dc0e7b8032768544e)), closes [#1962](https://github.com/BeppeTemp/cartographer/issues/1962)
* **dev:** a red train is bisected with the confirmed tests only ([b3eaac1](https://github.com/BeppeTemp/cartographer/commit/b3eaac11845106ead10858c0c2d157712488d5fb))

## [0.28.0](https://github.com/BeppeTemp/cartographer/compare/v0.27.3...v0.28.0) (2026-11-07)


### Atlas

#### Features

* the client panel tags each client native, degraded, skipped ([f2564fd](https://github.com/BeppeTemp/cartographer/commit/f2564fd39b138a55f5b323d09d2e389562ae4470))

#### Bug Fixes

* a stale tab is told to reload, bundle files carry validators, the source hash ignores untracked files ([#1588](https://github.com/BeppeTemp/cartographer/issues/1588)) ([02f9f50](https://github.com/BeppeTemp/cartographer/commit/02f9f50b0ecdfbb6a7f945a48c7db0421e313014))
* aborted fetches are dropped and filters follow the KB ([#1582](https://github.com/BeppeTemp/cartographer/issues/1582)) ([095d693](https://github.com/BeppeTemp/cartographer/commit/095d6935868e8c0c8859a81925ffb9ad817f2120))
* camera motion independent of the frame rate, calendar-day histogram and timeline, replay details, dead web code removed ([#1683](https://github.com/BeppeTemp/cartographer/issues/1683)) ([8aac16a](https://github.com/BeppeTemp/cartographer/commit/8aac16a1cc17a3c0958b01b42f2a528f71a78ab8))
* camera rotation, damping and eases run at the same speed at ([8aac16a](https://github.com/BeppeTemp/cartographer/commit/8aac16a1cc17a3c0958b01b42f2a528f71a78ab8))
* client modes of an artifact are judged on the files the resolver reads ([ba3447e](https://github.com/BeppeTemp/cartographer/commit/ba3447eb96b71872ca1bfafcde64bfaeb6f02f28)), closes [#1777](https://github.com/BeppeTemp/cartographer/issues/1777)
* content that cannot be decoded or rendered no longer takes down the Atlas UI ([#1633](https://github.com/BeppeTemp/cartographer/issues/1633)) ([16ccbca](https://github.com/BeppeTemp/cartographer/commit/16ccbca3c3194ad0f1be3d0aa51fdcd74b9b5dd7))
* Health, Settings, Instructions and palette correctness, and the last unused UI API parameter ([#1617](https://github.com/BeppeTemp/cartographer/issues/1617)) ([0373c6e](https://github.com/BeppeTemp/cartographer/commit/0373c6e37ca1403ee05fa17c51cabed52341fb3c))
* Markdown links stay inside the Atlas ([#1585](https://github.com/BeppeTemp/cartographer/issues/1585)) ([9e67fbf](https://github.com/BeppeTemp/cartographer/commit/9e67fbf80da9063128dde9eeaa94d189d1bf9ad1))
* the Activity histogram has one bar per calendar day across ([8aac16a](https://github.com/BeppeTemp/cartographer/commit/8aac16a1cc17a3c0958b01b42f2a528f71a78ab8))
* the growth replay survives a KB switch and seeds from one helper ([#1560](https://github.com/BeppeTemp/cartographer/issues/1560)) ([1883735](https://github.com/BeppeTemp/cartographer/commit/1883735f19c3ccebd0e1b5dec420bba9e7455abc))
* the growth timeline labels the days it groups, the Video ([8aac16a](https://github.com/BeppeTemp/cartographer/commit/8aac16a1cc17a3c0958b01b42f2a528f71a78ab8))
* the physics tests no longer time out on a loaded host ([1ffee5e](https://github.com/BeppeTemp/cartographer/commit/1ffee5ea4ca3548c29e73f4ddd96729381e2ad7a)), closes [#1723](https://github.com/BeppeTemp/cartographer/issues/1723)
* the setData knock has a ceiling ([#1580](https://github.com/BeppeTemp/cartographer/issues/1580)) ([b7defa6](https://github.com/BeppeTemp/cartographer/commit/b7defa646b7e6353ae65723b033d7e683933213f))
* the Settings groups, the not-found remedy and the settings report follow the server and placeholders keys ([fd1f9c0](https://github.com/BeppeTemp/cartographer/commit/fd1f9c098657c84291b099805214ce73be8ad04f))
* the UI API drops unread git blocks and an orphan route, and caches births by HEAD ([#1595](https://github.com/BeppeTemp/cartographer/issues/1595)) ([49d457b](https://github.com/BeppeTemp/cartographer/commit/49d457b11333c303479c78d9ba1658c5d50bbbc8))


### MCP tools

#### Features

* list plugin tools on the last tools/list page and run their tools/call locally ([bec959b](https://github.com/BeppeTemp/cartographer/commit/bec959ba64e6dbe313031fc3b9b134a7309f5305))
* serve plugin tools through the local bridge ([bec959b](https://github.com/BeppeTemp/cartographer/commit/bec959ba64e6dbe313031fc3b9b134a7309f5305))
* the plugin-only bridge scope behaves like the HTTP entry: read-write, no roots question, no unbound note ([fa1f1ad](https://github.com/BeppeTemp/cartographer/commit/fa1f1ad30d4f737b36987382d263b174437363e0))

#### Bug Fixes

* a failed audit rotation leaves no phantom checkpoint, and reference scans report what they could not read ([#1677](https://github.com/BeppeTemp/cartographer/issues/1677)) ([475d8df](https://github.com/BeppeTemp/cartographer/commit/475d8df17cfd1fe8e2b5a7aa38f8e03e77281183))
* a failed rotation leaves no phantom checkpoint, an archive dir ([475d8df](https://github.com/BeppeTemp/cartographer/commit/475d8df17cfd1fe8e2b5a7aa38f8e03e77281183))
* a failed write leaves the tree at HEAD ([#1549](https://github.com/BeppeTemp/cartographer/issues/1549)) ([5bd4424](https://github.com/BeppeTemp/cartographer/commit/5bd4424f7f34cd16a62729f31b006126266ab903))
* a large file in an artifact cannot exhaust server memory ([#1541](https://github.com/BeppeTemp/cartographer/issues/1541)) ([8671f43](https://github.com/BeppeTemp/cartographer/commit/8671f43651ccf5fbfbace4fa31160ee1003802a4))
* a panic in a tool call no longer ends the process ([#1516](https://github.com/BeppeTemp/cartographer/issues/1516)) ([98457b6](https://github.com/BeppeTemp/cartographer/commit/98457b6fe391b54c4a0a3bc7a77f83eda5cfb6b8))
* a restricted caller reads history, past revisions and commit text only inside its perimeter ([#1639](https://github.com/BeppeTemp/cartographer/issues/1639)) ([0d537c8](https://github.com/BeppeTemp/cartographer/commit/0d537c85fb5de47e396905eae40a966c57b6f0f6))
* a same-host reverse proxy is not answered with 403 ([#1559](https://github.com/BeppeTemp/cartographer/issues/1559)) ([b4a884a](https://github.com/BeppeTemp/cartographer/commit/b4a884ad82b12c5bef4de123137eb3018023f1bb))
* artifact paths refuse hidden segments and the KB never records a gitlink ([#1620](https://github.com/BeppeTemp/cartographer/issues/1620)) ([46157cb](https://github.com/BeppeTemp/cartographer/commit/46157cbdd3ebed36c5bc4e85f57c4ecfc851699d))
* artifact_move and concept_transfer keep the tracked execute bit on a filesystem without one ([6172a8e](https://github.com/BeppeTemp/cartographer/commit/6172a8ef73e49120c3b6063912d0d89776d25c97)), closes [#1712](https://github.com/BeppeTemp/cartographer/issues/1712)
* artifacts, skills and the server's local state are read and written only through regular files of the KB tree ([#1634](https://github.com/BeppeTemp/cartographer/issues/1634)) ([01403f0](https://github.com/BeppeTemp/cartographer/commit/01403f052523a88ec2ec9a89b34360b2d443a5a8))
* audit export to stdout fails with exit 1 when the write fails ([475d8df](https://github.com/BeppeTemp/cartographer/commit/475d8df17cfd1fe8e2b5a7aa38f8e03e77281183))
* audit lines verify only in the form the writer produced, and the routed mount audits the calls it refuses ([#1627](https://github.com/BeppeTemp/cartographer/issues/1627)) ([7558a91](https://github.com/BeppeTemp/cartographer/commit/7558a91f678f3551c3e75616fb4bf9aa8575bc6a))
* bounded warn-once map and a bounded patch hint ([#1542](https://github.com/BeppeTemp/cartographer/issues/1542)) ([a456286](https://github.com/BeppeTemp/cartographer/commit/a4562861c9b24844a459933cbdb4f5e9bd5b2627))
* changes_since sees expanded concepts, concept_move refuses colliding targets, curated index entries land under their heading, titled links are links, transfer and collapse ignore editor junk ([#1613](https://github.com/BeppeTemp/cartographer/issues/1613)) ([c3dd590](https://github.com/BeppeTemp/cartographer/commit/c3dd590350893db418a17aa8fb4253d48ffb787a))
* concept_delete counts the citers of a Source whose frontmatter ([475d8df](https://github.com/BeppeTemp/cartographer/commit/475d8df17cfd1fe8e2b5a7aa38f8e03e77281183))
* concept_delete removes the deleted concept's line from the curated index ([90d9ce2](https://github.com/BeppeTemp/cartographer/commit/90d9ce2472b66d1bfd98355bd7dfc7e67a235789)), closes [#1764](https://github.com/BeppeTemp/cartographer/issues/1764)
* concept_merge needs the whole-KB write grant ([#1629](https://github.com/BeppeTemp/cartographer/issues/1629)) ([0846fcb](https://github.com/BeppeTemp/cartographer/commit/0846fcbe710521a87abaa947a47a45f164a18f21))
* concept_move refuses an unparsable linker before moving ([#1555](https://github.com/BeppeTemp/cartographer/issues/1555)) ([c1d97c1](https://github.com/BeppeTemp/cartographer/commit/c1d97c1873615d6a91e899b09ba4f514a56ba53f))
* frontmatter numbers keep the text they were sent with ([#1573](https://github.com/BeppeTemp/cartographer/issues/1573)) ([b8e7318](https://github.com/BeppeTemp/cartographer/commit/b8e73181044a4c48891a55ed5aa1d13ebf8cf1ae))
* graph depth and query arguments have documented caps ([#1622](https://github.com/BeppeTemp/cartographer/issues/1622)) ([17fc7b8](https://github.com/BeppeTemp/cartographer/commit/17fc7b856c745bd241f2ae94143709d0b0893ef3))
* handlers refuse arguments of the wrong type, and work_list paging cannot overflow ([#1543](https://github.com/BeppeTemp/cartographer/issues/1543)) ([185821a](https://github.com/BeppeTemp/cartographer/commit/185821a28e02af71a4e405463177335b765fb82b))
* history truncation flag, root community label, PPR residue ([#1583](https://github.com/BeppeTemp/cartographer/issues/1583)) ([1ea3407](https://github.com/BeppeTemp/cartographer/commit/1ea3407f2de5c0a78625815342951075989bc153))
* last_doctor only moves on a doctor session's own line ([#1557](https://github.com/BeppeTemp/cartographer/issues/1557)) ([bc4db67](https://github.com/BeppeTemp/cartographer/commit/bc4db67ae86c22532fe81d4f0ad6090fbf40b3f7))
* the artifact path guard refuses a path with a control character ([c27dc6d](https://github.com/BeppeTemp/cartographer/commit/c27dc6d6e40dd966b83689d2de26f6301f80c4b1))
* the artifact_move reference scan reports a file it could not ([475d8df](https://github.com/BeppeTemp/cartographer/commit/475d8df17cfd1fe8e2b5a7aa38f8e03e77281183))
* the auto-repair log mode check is skipped where the filesystem has no POSIX modes ([#1601](https://github.com/BeppeTemp/cartographer/issues/1601)) ([76d4db0](https://github.com/BeppeTemp/cartographer/commit/76d4db0fe19035b9f23b43cb402b048f22c39148))
* the entry tools stay in view of clients that hide MCP tools ([96ae2cd](https://github.com/BeppeTemp/cartographer/commit/96ae2cd652270d4f2bd1d8b195c8deaac3e25bcb)), closes [#1714](https://github.com/BeppeTemp/cartographer/issues/1714)
* the read-access log is flushed at shutdown ([#1529](https://github.com/BeppeTemp/cartographer/issues/1529)) ([bf02704](https://github.com/BeppeTemp/cartographer/commit/bf027040b079c3a17d89d9c86ed731d318400e2e))
* the roster sees routed traffic, initialize advertises only what is served ([#1571](https://github.com/BeppeTemp/cartographer/issues/1571)) ([e587346](https://github.com/BeppeTemp/cartographer/commit/e587346e6250c68b4348265945cb9d02e2d69d80))
* the search-miss budget test no longer depends on record timing ([#1546](https://github.com/BeppeTemp/cartographer/issues/1546)) ([311e638](https://github.com/BeppeTemp/cartographer/commit/311e63887898bbca3b05225cb2a20adc93a05ea2))
* the search-miss log survives a long query ([#1521](https://github.com/BeppeTemp/cartographer/issues/1521)) ([9c4f929](https://github.com/BeppeTemp/cartographer/commit/9c4f929ff63e54899ea53354ca2a54cf573a341e))
* the secrets panel walks a file in constant memory and bounds its nesting ([#1626](https://github.com/BeppeTemp/cartographer/issues/1626)) ([b47e0c5](https://github.com/BeppeTemp/cartographer/commit/b47e0c540dab5cdf8da79b88c3a5c5198ff0bb50))
* tool errors show paths relative to the KB, two documented limits ([#1635](https://github.com/BeppeTemp/cartographer/issues/1635)) ([ca3df20](https://github.com/BeppeTemp/cartographer/commit/ca3df20702de04aae06b4e964a3a6fc1a3b49309))


### Lint & repair

#### Features

* check requires declarations ([#1672](https://github.com/BeppeTemp/cartographer/issues/1672)) ([c7042da](https://github.com/BeppeTemp/cartographer/commit/c7042da2d8760cc710bc13a4cde5abfd5364296a))
* suggest requires declarations in kb_review ([#1678](https://github.com/BeppeTemp/cartographer/issues/1678)) ([e0b18f8](https://github.com/BeppeTemp/cartographer/commit/e0b18f8b6d06d0fd129b74fc0a99cb249452f3e0))

#### Bug Fixes

* a BOM file keeps its frontmatter through lint and kb_repair ([#1611](https://github.com/BeppeTemp/cartographer/issues/1611)) ([54f3ad3](https://github.com/BeppeTemp/cartographer/commit/54f3ad32fcfdc123c5c2db6657e843cd925f6022))
* ambiguous expanded concept, the direct file wins everywhere ([#1532](https://github.com/BeppeTemp/cartographer/issues/1532)) ([127297e](https://github.com/BeppeTemp/cartographer/commit/127297e8fcfd45ba89d97d5633e15ae0709c3afa))
* auto-repair text rewrites that damage content ([#1528](https://github.com/BeppeTemp/cartographer/issues/1528)) ([e3c9cba](https://github.com/BeppeTemp/cartographer/commit/e3c9cba39b4e9dc078ddf8f5bffd8330f9672f4e))
* legacy_path rewrites only path prefixes ([#1519](https://github.com/BeppeTemp/cartographer/issues/1519)) ([1576866](https://github.com/BeppeTemp/cartographer/commit/157686604a3230bc803df011e11b2c50a7a11e4b))
* one fence rule for every check of the package ([#1517](https://github.com/BeppeTemp/cartographer/issues/1517)) ([1c2971c](https://github.com/BeppeTemp/cartographer/commit/1c2971c9c452c6c58f12ac6af49f5b9cb4d077ec))
* one list-item regex for the links section ([#1564](https://github.com/BeppeTemp/cartographer/issues/1564)) ([3d304dc](https://github.com/BeppeTemp/cartographer/commit/3d304dcef48bce81312001ab7bb793def138ac29))
* potential_secret scans every frontmatter line ([#1625](https://github.com/BeppeTemp/cartographer/issues/1625)) ([dd2a5be](https://github.com/BeppeTemp/cartographer/commit/dd2a5be230a5ea0b33982501aa3a3a56079f3b82))
* Run and ScopedCheck agree ([#1535](https://github.com/BeppeTemp/cartographer/issues/1535)) ([ef068ca](https://github.com/BeppeTemp/cartographer/commit/ef068cae9c4d8faf2964c221d59a9763cfc5d7a3))
* the auto-repair log is bounded and survives an oversize line ([#1565](https://github.com/BeppeTemp/cartographer/issues/1565)) ([49455ba](https://github.com/BeppeTemp/cartographer/commit/49455ba06cfef59046ca099efc5770cd51afff51))
* the heartbeat quota skips removals and rotates ([#1554](https://github.com/BeppeTemp/cartographer/issues/1554)) ([0b947b8](https://github.com/BeppeTemp/cartographer/commit/0b947b80c31073d0fe15d687de6ff9cad6ef98f9))
* the links section is found outside fences only ([#1525](https://github.com/BeppeTemp/cartographer/issues/1525)) ([a214835](https://github.com/BeppeTemp/cartographer/commit/a214835b853951d2f16715a779bba2bb7edc14ce))
* the write gate accepts what the contract produces ([#1551](https://github.com/BeppeTemp/cartographer/issues/1551)) ([9ea68c4](https://github.com/BeppeTemp/cartographer/commit/9ea68c4dd51fef8d12c44705afad13be5da63560))
* work_list skips the checklists under a map's procedure headings ([#1476](https://github.com/BeppeTemp/cartographer/issues/1476)) ([ba5c7f7](https://github.com/BeppeTemp/cartographer/commit/ba5c7f707a2f0daeea46c9a0a5c58fb4f64cd023))


### Client & CLI

#### Features

* a Moved primitive for settings files, the server git identity moves into git.identities.default ([8b287a1](https://github.com/BeppeTemp/cartographer/commit/8b287a147c80440ecaa19e26ce9433eb795af6b4))
* a provider with an active plugin tool uses the stdio bridge, with the access it had ([fa1f1ad](https://github.com/BeppeTemp/cartographer/commit/fa1f1ad30d4f737b36987382d263b174437363e0))
* add cartographer call for one-shot MCP tool calls ([#1653](https://github.com/BeppeTemp/cartographer/issues/1653)) ([8ad49ef](https://github.com/BeppeTemp/cartographer/commit/8ad49efc8722f19dabb7afa60987de4c06a48ac4))
* add the cartographer-cli bundled skill ([#1658](https://github.com/BeppeTemp/cartographer/issues/1658)) ([e2f1067](https://github.com/BeppeTemp/cartographer/commit/e2f1067eadfd1ee4ca1a0b4bf9af515b4c308092))
* agents are installed as skills on clients without ([7ae132e](https://github.com/BeppeTemp/cartographer/commit/7ae132e0d37ce804af1bb49741df54a3c9c47cd3))
* approvals live in their own fail-closed machine file ([2cb7a33](https://github.com/BeppeTemp/cartographer/commit/2cb7a33949aba8d87ab07842f632e9ed44695801))
* approve, update, enable, disable and remove plugins ([7a63f9d](https://github.com/BeppeTemp/cartographer/commit/7a63f9d21430a5f4511ad842da47b0f316192c3d))
* call a plugin's script with settings, limits and typed errors ([ab5c6ca](https://github.com/BeppeTemp/cartographer/commit/ab5c6caea6d3ae89b4bb27a567b3946b0488907e))
* carry the active plugin set into Apply and hold the lock entries of an unreadable plugin ([265134e](https://github.com/BeppeTemp/cartographer/commit/265134ef330d2a14e94aef30ce6627a979a54bcc))
* cartographer client realign [--reorder] runs the sync realignment on demand, with the schema order on request ([2ddda00](https://github.com/BeppeTemp/cartographer/commit/2ddda00fe2ca10b273d4cec6a8b79b509047aa86))
* cartographer client symlinks adds, removes and lists the entries ([ce723c8](https://github.com/BeppeTemp/cartographer/commit/ce723c89e903725c72efc6d3d7175ccf0fff7a40))
* cartographer hook dispatch runs the Cline hooks of one event ([#1659](https://github.com/BeppeTemp/cartographer/issues/1659)) ([e8d38cf](https://github.com/BeppeTemp/cartographer/commit/e8d38cf3ca883d1cf1efbccbb85fdd53ed3c7179))
* cartographer tray command with restart and open actions ([#1484](https://github.com/BeppeTemp/cartographer/issues/1484)) ([1b390a8](https://github.com/BeppeTemp/cartographer/commit/1b390a862c55e8deaf31464179d0efd0ef5cd336))
* Cline hooks are wired through an owned dispatcher in the Cline hooks folder ([#1663](https://github.com/BeppeTemp/cartographer/issues/1663)) ([d790df7](https://github.com/BeppeTemp/cartographer/commit/d790df72af338b89240ad81df9842236268ea582))
* Cline is a provider ([#1654](https://github.com/BeppeTemp/cartographer/issues/1654)) ([90d30b4](https://github.com/BeppeTemp/cartographer/commit/90d30b45219dca91e2deda7d3ab76d94be13e652))
* connect --access, workspace resolve and the usage report say why the bridge is used and report isolation none for a plugin-only bridge ([fa1f1ad](https://github.com/BeppeTemp/cartographer/commit/fa1f1ad30d4f737b36987382d263b174437363e0))
* degrade agents to skills where a client has no subagents ([#1679](https://github.com/BeppeTemp/cartographer/issues/1679)) ([7ae132e](https://github.com/BeppeTemp/cartographer/commit/7ae132e0d37ce804af1bb49741df54a3c9c47cd3))
* deliver plugin skills, agents and hooks to connected clients ([265134e](https://github.com/BeppeTemp/cartographer/commit/265134ef330d2a14e94aef30ce6627a979a54bcc))
* destination cells for plugin providers ([a25ff7b](https://github.com/BeppeTemp/cartographer/commit/a25ff7b47031ea37f3607ccfe7eb6b1544e1381c))
* destination cells, MCP modes and hooks for plugin providers ([a25ff7b](https://github.com/BeppeTemp/cartographer/commit/a25ff7b47031ea37f3607ccfe7eb6b1544e1381c))
* disconnect, reconnect and the sync summary name allow_symlinks beside the replace-the-link advice ([f0e0496](https://github.com/BeppeTemp/cartographer/commit/f0e04964a076219051f396dfc6eb71c4e0743511))
* doctor reports a listed symlink destination as info and gives an unlisted one a fix that lists it, and the mcp-entries fix names the key beside the replacement ([f0e0496](https://github.com/BeppeTemp/cartographer/commit/f0e04964a076219051f396dfc6eb71c4e0743511))
* dry-run reports would write through symlink X -&gt; Y ([ce723c8](https://github.com/BeppeTemp/cartographer/commit/ce723c89e903725c72efc6d3d7175ccf0fff7a40))
* fetch plugins from git or a folder ([0acd7b7](https://github.com/BeppeTemp/cartographer/commit/0acd7b7f112d17fa0ec55000d60e5181f1793215))
* follow a listed symlink and preserve it ([b2b1c47](https://github.com/BeppeTemp/cartographer/commit/b2b1c471c05c1884d37238fcb8112e82e2368010))
* git.identity retired into git.identities.default, the legacy git.author_* keys migrate to the new entry, the messages and docs name it ([8b287a1](https://github.com/BeppeTemp/cartographer/commit/8b287a147c80440ecaa19e26ce9433eb795af6b4))
* http.request checks scheme, host, redirects and the dialed address against the manifest ([0a404d6](https://github.com/BeppeTemp/cartographer/commit/0a404d60737868f1a9b7440d276bd2223f3df97e))
* install plugins from setup and connect ([f5a3455](https://github.com/BeppeTemp/cartographer/commit/f5a3455b65e8479d3336fb759520b21cba84efeb))
* list plugins in status, agents and doctor ([3ed1c4f](https://github.com/BeppeTemp/cartographer/commit/3ed1c4f5cfba65e77b83b1dd4fa68b4a5a3a6475))
* list the plugin command and delete the plugin switch and the hidden schema row ([b4b5cbe](https://github.com/BeppeTemp/cartographer/commit/b4b5cbe77566120208d92ed7ac20c979d502fe67))
* MCP modes and hooks for plugin providers ([a25ff7b](https://github.com/BeppeTemp/cartographer/commit/a25ff7b47031ea37f3607ccfe7eb6b1544e1381c))
* MCPClient.ListTools returns the tools with their read-only annotation ([ba6885f](https://github.com/BeppeTemp/cartographer/commit/ba6885f5b4081cb23e1d6120c67bc80f3f8f167f))
* one anchor expander for the providers resolver and the file capabilities, and a glob matcher for the manifest's dialect ([fee77c6](https://github.com/BeppeTemp/cartographer/commit/fee77c65d0de57478f41ec6fdb9f236e42bd21a2))
* parse a plugin source as a folder, a git remote or a remote at a ref ([0acd7b7](https://github.com/BeppeTemp/cartographer/commit/0acd7b7f112d17fa0ec55000d60e5181f1793215))
* per-client capability table and ledger parity ([#1656](https://github.com/BeppeTemp/cartographer/issues/1656)) ([42930f9](https://github.com/BeppeTemp/cartographer/commit/42930f970a37a0bd5f26923397ac22015acee781))
* Pi hooks run through a generated extension ([#1614](https://github.com/BeppeTemp/cartographer/issues/1614)) ([54ff12d](https://github.com/BeppeTemp/cartographer/commit/54ff12df29710b30be8aadc3d1126cc496e31906))
* Pi is a provider (MCP through the bridge, skills, instructions) ([#1603](https://github.com/BeppeTemp/cartographer/issues/1603)) ([cd8c735](https://github.com/BeppeTemp/cartographer/commit/cd8c735f2d17b9f8073018bdf96724b5b3fcdd52))
* plugin as an artifact source, fail closed ([08fe9ae](https://github.com/BeppeTemp/cartographer/commit/08fe9ae56cd616f8abc53abc0aaedee054a56bc5))
* plugin commands, sync and connect events, and plugin config ([2726d6c](https://github.com/BeppeTemp/cartographer/commit/2726d6ced7a305dde868e666e533cebf9093f9c2))
* plugin contribution points and tree reader ([a400cd1](https://github.com/BeppeTemp/cartographer/commit/a400cd1650027dc2d73d5f196aacce181af27b3a))
* plugin manifest ([ebe1065](https://github.com/BeppeTemp/cartographer/commit/ebe106593ce7d5727f0bf0bee5ebf42348d414eb))
* plugin providers: descriptor format and registration beside the built-in ones ([44a99a7](https://github.com/BeppeTemp/cartographer/commit/44a99a7a92eed7643a0000dd2458d0c653ac1500))
* plugin scripts call KB tools, read-only unless the manifest says write ([ba6885f](https://github.com/BeppeTemp/cartographer/commit/ba6885f5b4081cb23e1d6120c67bc80f3f8f167f))
* plugin scripts load: Starlark plugin.star and lib/ register commands, tools and events ([6777c03](https://github.com/BeppeTemp/cartographer/commit/6777c031045bd621cae40e01caa2bbc744fc876f))
* plugin scripts reach the network and the environment only as their manifest allows ([0a404d6](https://github.com/BeppeTemp/cartographer/commit/0a404d60737868f1a9b7440d276bd2223f3df97e))
* plugin scripts read and write files under home, never Cartographer's own state ([fee77c6](https://github.com/BeppeTemp/cartographer/commit/fee77c65d0de57478f41ec6fdb9f236e42bd21a2))
* providers, knowledge_bases and defaults groups in the client file ([0733c14](https://github.com/BeppeTemp/cartographer/commit/0733c14866843b1ec51949b43d54acf055d6fac6))
* providers.&lt;provider&gt;.allow_symlinks to write through dotfile-managed links ([ce723c8](https://github.com/BeppeTemp/cartographer/commit/ce723c89e903725c72efc6d3d7175ccf0fff7a40))
* read, validate and register providers.&lt;provider&gt;.allow_symlinks, from the home client file only ([ce723c8](https://github.com/BeppeTemp/cartographer/commit/ce723c89e903725c72efc6d3d7175ccf0fff7a40))
* register plugin providers at start and preview them ([641aa80](https://github.com/BeppeTemp/cartographer/commit/641aa80a05a31f5f4029c8a92e5fc9acddf7788b))
* register plugin providers beside the built-in ones ([44a99a7](https://github.com/BeppeTemp/cartographer/commit/44a99a7a92eed7643a0000dd2458d0c653ac1500))
* Registry.Moved, Registry.MovedConflicts and the refusal of a conflicting pair in settingschema ([8b287a1](https://github.com/BeppeTemp/cartographer/commit/8b287a147c80440ecaa19e26ce9433eb795af6b4))
* report a listed symlink as followed and name the key in every refusal fix ([f0e0496](https://github.com/BeppeTemp/cartographer/commit/f0e04964a076219051f396dfc6eb71c4e0743511))
* report degraded and skipped artifacts ([#1690](https://github.com/BeppeTemp/cartographer/issues/1690)) ([9ba7e54](https://github.com/BeppeTemp/cartographer/commit/9ba7e54e28f2f745372e7792c66b0e55867a9a20))
* requires on skill, agent and hook ([#1661](https://github.com/BeppeTemp/cartographer/issues/1661)) ([19c6539](https://github.com/BeppeTemp/cartographer/commit/19c6539f7e28b03b01f06d02e83e9d68c76efaa1))
* run a plugin's command as cartographer &lt;plugin&gt; &lt;command&gt; ([2726d6c](https://github.com/BeppeTemp/cartographer/commit/2726d6ced7a305dde868e666e533cebf9093f9c2))
* run plugin handlers after sync and connect, outside the client lock ([2726d6c](https://github.com/BeppeTemp/cartographer/commit/2726d6ced7a305dde868e666e533cebf9093f9c2))
* safewrite follows listed symlinks, keeps the link and refuses a target that is not writable ([b2b1c47](https://github.com/BeppeTemp/cartographer/commit/b2b1c471c05c1884d37238fcb8112e82e2368010)), closes [#1692](https://github.com/BeppeTemp/cartographer/issues/1692)
* server and placeholders groups in the client file ([fd1f9c0](https://github.com/BeppeTemp/cartographer/commit/fd1f9c098657c84291b099805214ce73be8ad04f))
* set a plugin's settings with plugin config, without a new approval ([2726d6c](https://github.com/BeppeTemp/cartographer/commit/2726d6ced7a305dde868e666e533cebf9093f9c2))
* settingschema.Key.Hidden keeps a key out of the file comments, the config view, the settings report and the example file ([fee879f](https://github.com/BeppeTemp/cartographer/commit/fee879f3329ccbeb66dde0a79527777d95b2d4e2))
* skip artifacts whose requirements are not met ([#1685](https://github.com/BeppeTemp/cartographer/issues/1685)) ([2b9fb43](https://github.com/BeppeTemp/cartographer/commit/2b9fb43e98381afc0c26a444618308358ebd55ef))
* tell each client what it received ([#1697](https://github.com/BeppeTemp/cartographer/issues/1697)) ([f2564fd](https://github.com/BeppeTemp/cartographer/commit/f2564fd39b138a55f5b323d09d2e389562ae4470))
* the approvals and the sync-timer and tray opt-outs move out of the YAML into .cartographer-machine.json (D-new-approvals-file), which approves nothing and migrates nothing when missing after the migration or unreadable; the old YAML is backed up, approvals_migrated stays in the YAML as a tombstone and the opt-outs stay copied in the state file for older clients ([2cb7a33](https://github.com/BeppeTemp/cartographer/commit/2cb7a33949aba8d87ab07842f632e9ed44695801))
* the client file is migrated in schema order and client realign --reorder rewrites it ([2ddda00](https://github.com/BeppeTemp/cartographer/commit/2ddda00fe2ca10b273d4cec6a8b79b509047aa86))
* the instructions block names agents installed as skills, ([f2564fd](https://github.com/BeppeTemp/cartographer/commit/f2564fd39b138a55f5b323d09d2e389562ae4470))
* the instructions block names the skills and agents a client has no place for ([2a8771a](https://github.com/BeppeTemp/cartographer/commit/2a8771ad579ada31c177d255ef68498b57fd95b1))
* the plugin command: new, validate, install, list, show ([65d41b3](https://github.com/BeppeTemp/cartographer/commit/65d41b3c014c4b010bc41829b15b501acb2c56e3))
* the plugin store and the plugins config key ([fee879f](https://github.com/BeppeTemp/cartographer/commit/fee879f3329ccbeb66dde0a79527777d95b2d4e2))
* the plugins config key with Plugin, SetPlugin, RemovePlugin and load validation naming the offending key ([fee879f](https://github.com/BeppeTemp/cartographer/commit/fee879f3329ccbeb66dde0a79527777d95b2d4e2))
* the providers contribution point: descriptor format ([44a99a7](https://github.com/BeppeTemp/cartographer/commit/44a99a7a92eed7643a0000dd2458d0c653ac1500))
* the schema, Load, Save and the realignment use providers.*, knowledge_bases.* and defaults.unbound_access, the flat maps stay readable through Retired.Moved ([0733c14](https://github.com/BeppeTemp/cartographer/commit/0733c14866843b1ec51949b43d54acf055d6fac6))
* the schema, Load, Save and the realignment use server.* and placeholders.*, the flat names stay readable through Retired.Moved ([fd1f9c0](https://github.com/BeppeTemp/cartographer/commit/fd1f9c098657c84291b099805214ce73be8ad04f))
* the tray starts at logon, installed by service install ([#1494](https://github.com/BeppeTemp/cartographer/issues/1494)) ([c2306f8](https://github.com/BeppeTemp/cartographer/commit/c2306f8d6387440f478773b6b50bfd732c7be753))
* the tray wears the brand mark and shows the agents and the KBs ([#1495](https://github.com/BeppeTemp/cartographer/issues/1495)) ([889d805](https://github.com/BeppeTemp/cartographer/commit/889d80518799602742081860015accb76d3b8937))
* tray core: health model, poll loop and generated icons (no command yet) ([#1482](https://github.com/BeppeTemp/cartographer/issues/1482)) ([39775ba](https://github.com/BeppeTemp/cartographer/commit/39775bae987c3499186ad3e528ed9e3fc263e99b))
* tray icon in the macOS menu bar (purego, no cgo) ([#1493](https://github.com/BeppeTemp/cartographer/issues/1493)) ([992ef2d](https://github.com/BeppeTemp/cartographer/commit/992ef2d56f6c2553df231267ba9c9a4264a91f72))
* tray icon in the Windows notification area ([#1485](https://github.com/BeppeTemp/cartographer/issues/1485)) ([2d50689](https://github.com/BeppeTemp/cartographer/commit/2d506892463685263cc6d1874a5808fa38c34fb3))
* turn plugins on: the plugin command, README, docs, bundled skill and an example ([b4b5cbe](https://github.com/BeppeTemp/cartographer/commit/b4b5cbe77566120208d92ed7ac20c979d502fe67))
* UsesBridge is also true for an active plugin with tools, and plugin approval records the tools hint ([fa1f1ad](https://github.com/BeppeTemp/cartographer/commit/fa1f1ad30d4f737b36987382d263b174437363e0))

#### Bug Fixes

* `workspace unbind <provider> --all` returns the provider to the global scope, refuses an unknown provider and removes stray explicit entries; the last single-path unbind keeps the scope while derived bindings remain and says so ([9cd882e](https://github.com/BeppeTemp/cartographer/commit/9cd882e05608e09dc7352cec88cabe1f3631583d)), closes [#1784](https://github.com/BeppeTemp/cartographer/issues/1784) [#1785](https://github.com/BeppeTemp/cartographer/issues/1785)
* a bad client config is named, revoke says nothing to revoke, kb errors name their command ([#1602](https://github.com/BeppeTemp/cartographer/issues/1602)) ([486ee8b](https://github.com/BeppeTemp/cartographer/commit/486ee8b161edcae5cf9b1eeb695d129f3eed7b19))
* a cli-mode provider's call is narrowed by the folder's workspace bindings ([f3acf07](https://github.com/BeppeTemp/cartographer/commit/f3acf07b02ce7f380c5f47754ac78b6f7e6ff692)), closes [#1804](https://github.com/BeppeTemp/cartographer/issues/1804)
* a corrupted marker block is refused, not appended to or cut ([#1550](https://github.com/BeppeTemp/cartographer/issues/1550)) ([26c0c0a](https://github.com/BeppeTemp/cartographer/commit/26c0c0ad8260761b6ef4edf8cd4e8cb74b6bd2b8))
* a declared path default with a backslash or colon after the home prefix is refused, on the client and the server ([77760ef](https://github.com/BeppeTemp/cartographer/commit/77760ef4aae80258951b215cc5ba1a00c5ece2a0))
* a file the lock does not own does not make sync heal forever ([#1556](https://github.com/BeppeTemp/cartographer/issues/1556)) ([4e31746](https://github.com/BeppeTemp/cartographer/commit/4e3174620fc49eeca0b00141c41c6a78c80b5249))
* a kind the client has globally but not in a workspace is reported as skipped by sync, and `workspace bind` and `connect --workspace` warn with the kinds that lack a destination ([9cd882e](https://github.com/BeppeTemp/cartographer/commit/9cd882e05608e09dc7352cec88cabe1f3631583d))
* a Kiro agent that Kiro 3.x upgraded from our bytes is not drift, and V2-only keys are warned ([a96184c](https://github.com/BeppeTemp/cartographer/commit/a96184c1a32ab8d802890085a01392b5d501dd68)), closes [#1717](https://github.com/BeppeTemp/cartographer/issues/1717)
* a malformed or self-quoting artifact costs only itself ([#1575](https://github.com/BeppeTemp/cartographer/issues/1575)) ([bc280f4](https://github.com/BeppeTemp/cartographer/commit/bc280f459394462992a9c5db1a431c8862ab0bf8))
* a read through the bridge sends no author, and a one-shot call's hint names no session ([7f61b75](https://github.com/BeppeTemp/cartographer/commit/7f61b75caa6cc69c22d02d9de9f52384b875a06d)), closes [#1803](https://github.com/BeppeTemp/cartographer/issues/1803)
* a running server that is not ready shows as running, with the reason ([#1642](https://github.com/BeppeTemp/cartographer/issues/1642)) ([34b26ba](https://github.com/BeppeTemp/cartographer/commit/34b26ba18e4a3bbd5d7dda1fd1e5fa6aba144d37))
* a sync run without PATH keeps the MCP entries and the write-findings plugin ([12e420b](https://github.com/BeppeTemp/cartographer/commit/12e420bf12859d0562ba324f9669b5cfe80b26f7)), closes [#1715](https://github.com/BeppeTemp/cartographer/issues/1715)
* a usage-scan stamp slightly ahead of the clock still claims the window ([#1699](https://github.com/BeppeTemp/cartographer/issues/1699)) ([e19d91f](https://github.com/BeppeTemp/cartographer/commit/e19d91fc6db7bd6244db005e32521eb44950d03e))
* a wildcard deep inside a client folder no longer reaches Cartographer's state ([3119b92](https://github.com/BeppeTemp/cartographer/commit/3119b927f491fb2e94c18e12e0fd845429a4e77d)), closes [#1783](https://github.com/BeppeTemp/cartographer/issues/1783)
* a workspace file's per-KB instruction blocks follow the folder binding's order ([d2d7921](https://github.com/BeppeTemp/cartographer/commit/d2d792193f10fb1314a754d652587f8e82199ba6)), closes [#1809](https://github.com/BeppeTemp/cartographer/issues/1809)
* a workspace inside a repository gets the tracked-files check and the exclude block ([#1553](https://github.com/BeppeTemp/cartographer/issues/1553)) ([da18b9c](https://github.com/BeppeTemp/cartographer/commit/da18b9c080aabcf2a398755d8f492f2793fdba7c))
* align three messages with their siblings ([a03498d](https://github.com/BeppeTemp/cartographer/commit/a03498db032f099c8f595c33d9931707ec4f3ef6)), closes [#1776](https://github.com/BeppeTemp/cartographer/issues/1776)
* an unloadable .cartographer.yaml is never replaced by defaults ([#1514](https://github.com/BeppeTemp/cartographer/issues/1514)) ([520dc0f](https://github.com/BeppeTemp/cartographer/commit/520dc0fb2736b0b782b9c5a1867af605a1fda730))
* an unterminated info/exclude block does not eat the rest of the file ([#1561](https://github.com/BeppeTemp/cartographer/issues/1561)) ([0ac49f0](https://github.com/BeppeTemp/cartographer/commit/0ac49f0b68eb28c15e377014985b687b55acec74))
* artifact names and file paths from the server are validated, and a spelling Windows would rewrite is refused ([#1631](https://github.com/BeppeTemp/cartographer/issues/1631)) ([e8349a8](https://github.com/BeppeTemp/cartographer/commit/e8349a8113e87ca785241dfcf205c2b30b04b212))
* cap the heap growth of a plugin script run ([b6f938a](https://github.com/BeppeTemp/cartographer/commit/b6f938abe9e1634216dc9ec0d020e3a094e8786a)), closes [#1741](https://github.com/BeppeTemp/cartographer/issues/1741)
* cartographer call types key=value words by the tool's schema ([285c529](https://github.com/BeppeTemp/cartographer/commit/285c5296b50ebe9bf641abdd5ecbb1f54885c94c)), closes [#1802](https://github.com/BeppeTemp/cartographer/issues/1802)
* children of the service manager and the tray get no console window ([#1518](https://github.com/BeppeTemp/cartographer/issues/1518)) ([0b88d21](https://github.com/BeppeTemp/cartographer/commit/0b88d21e3beb7e38e343a4e948634cdd45194ec5))
* client JSON files keep their layout, and an unreadable one is never replaced ([#1570](https://github.com/BeppeTemp/cartographer/issues/1570)) ([f107a7e](https://github.com/BeppeTemp/cartographer/commit/f107a7e34dde1897467534ca9b7361edcd437639))
* Cline dispatcher test expects the .ps1 name on Windows ([#1667](https://github.com/BeppeTemp/cartographer/issues/1667)) ([3f6dada](https://github.com/BeppeTemp/cartographer/commit/3f6dada4a8682542a6b440b9bf7584091c7e28c3))
* connect and reconnect hold the client lock ([#1524](https://github.com/BeppeTemp/cartographer/issues/1524)) ([e5f9569](https://github.com/BeppeTemp/cartographer/commit/e5f95699d98afb8b80b7855e4c2c2684ef4316e8))
* connect names what a refused destination left unwired and exits 3 ([bfad39d](https://github.com/BeppeTemp/cartographer/commit/bfad39d43db49a2346d9fd958a959435f43fc0a2)), closes [#1693](https://github.com/BeppeTemp/cartographer/issues/1693)
* connect verifies the manifest before writing, reads the env URL on a first connect, validates the token env ([#1604](https://github.com/BeppeTemp/cartographer/issues/1604)) ([98dc3d1](https://github.com/BeppeTemp/cartographer/commit/98dc3d106384b9db3b601bebada7a3000aaa7182))
* dashboard badge follows the routed topology, busy guard, failed S reloads, column widths ([#1599](https://github.com/BeppeTemp/cartographer/issues/1599)) ([22ad67c](https://github.com/BeppeTemp/cartographer/commit/22ad67cd1ca5017215fddf549658246b34db3baf))
* dashboard sync is runSync, dashboard connect handles multi-KB and cleartext servers, an explicit empty binding gets no entry, workspace diagnostics ([#1612](https://github.com/BeppeTemp/cartographer/issues/1612)) ([83eb9a7](https://github.com/BeppeTemp/cartographer/commit/83eb9a7e9bd4dac50dc5f81e0f7ff6100c513331))
* docs/ at the top of a plugin tree is ignored like README*, and the unknown-entry message lists everything a tree may hold ([01ed452](https://github.com/BeppeTemp/cartographer/commit/01ed4522c6cfae7665611799fc488db4ddd73f2d)), closes [#1788](https://github.com/BeppeTemp/cartographer/issues/1788) [#1789](https://github.com/BeppeTemp/cartographer/issues/1789)
* every read-modify-write of .cartographer.yaml runs under the client lock ([#1520](https://github.com/BeppeTemp/cartographer/issues/1520)) ([b1a38c6](https://github.com/BeppeTemp/cartographer/commit/b1a38c6669ddc85c9e133ccf8a0795b973664696))
* git, sops and provisioning children get no console window ([#1522](https://github.com/BeppeTemp/cartographer/issues/1522)) ([6c93c2a](https://github.com/BeppeTemp/cartographer/commit/6c93c2a4a4c5cd7b3dfe00e37aff7f5555f3e076))
* glob-character home test runs on Windows ([#1664](https://github.com/BeppeTemp/cartographer/issues/1664)) ([ea36125](https://github.com/BeppeTemp/cartographer/commit/ea361252c2812885c72bdf9ed5073fdd3b4d1ca2))
* hook commands are shell-safe, the OpenCode plugin text is escaped, hook registrar edge cases ([#1618](https://github.com/BeppeTemp/cartographer/issues/1618)) ([4b345f9](https://github.com/BeppeTemp/cartographer/commit/4b345f9e332b677863def90aa3700a9af605973f))
* ignore docs/, list what a tree holds, show digests on an unbumped update ([01ed452](https://github.com/BeppeTemp/cartographer/commit/01ed4522c6cfae7665611799fc488db4ddd73f2d))
* import skips a symbolic link and a file over 600000 bytes, with a reason on stderr ([77760ef](https://github.com/BeppeTemp/cartographer/commit/77760ef4aae80258951b215cc5ba1a00c5ece2a0))
* keep warning lines on separate lines and name only MCP providers in the restart hint ([96787a3](https://github.com/BeppeTemp/cartographer/commit/96787a3a9b123b11ddfb7fa1c630ecb941e6d2da))
* launchd plists escape their paths, a Linux reinstall restarts an active unit ([#1526](https://github.com/BeppeTemp/cartographer/issues/1526)) ([01aaab9](https://github.com/BeppeTemp/cartographer/commit/01aaab9af845ede6509098d763d05eb194a9500a))
* mcp.stale may name a derived file, and {documents} reaches a global instructions cell ([2752c71](https://github.com/BeppeTemp/cartographer/commit/2752c71e7ad26440a64aba5a57c23747f01ee4c9)), closes [#1781](https://github.com/BeppeTemp/cartographer/issues/1781) [#1782](https://github.com/BeppeTemp/cartographer/issues/1782)
* name oversized responses, bind before bootstrap, verify service uninstall ([#1584](https://github.com/BeppeTemp/cartographer/issues/1584)) ([736086c](https://github.com/BeppeTemp/cartographer/commit/736086c5702e9c78e20201de5094c7467a30435d))
* names and text from a server never reach the terminal with control characters ([c27dc6d](https://github.com/BeppeTemp/cartographer/commit/c27dc6d6e40dd966b83689d2de26f6301f80c4b1))
* never remove a followed symlink, rewrite the file through it and keep TrustCodexProject strict ([b2b1c47](https://github.com/BeppeTemp/cartographer/commit/b2b1c471c05c1884d37238fcb8112e82e2368010))
* no ghost icon after a tray stop on Windows ([#1533](https://github.com/BeppeTemp/cartographer/issues/1533)) ([5b7ec77](https://github.com/BeppeTemp/cartographer/commit/5b7ec77d2d437115e000c2bfba308b52a15626c4))
* one failing workspace costs only its own provider ([#1572](https://github.com/BeppeTemp/cartographer/issues/1572)) ([cf72e1a](https://github.com/BeppeTemp/cartographer/commit/cf72e1a942d6dabc799fa2106ef996f15b1723a8))
* paths stores what the user meant ([#1531](https://github.com/BeppeTemp/cartographer/issues/1531)) ([11025b0](https://github.com/BeppeTemp/cartographer/commit/11025b09d0a7a55b7eef0c54b7c6b43938c70e1f))
* Pi hooks work on Windows: the synthetic hook lock keys are slash form on every host ([470b6f3](https://github.com/BeppeTemp/cartographer/commit/470b6f3364f12c337b6c910abbf8ebfa375e458f))
* print a server issue once per run whatever projection reports it ([ae9c4a7](https://github.com/BeppeTemp/cartographer/commit/ae9c4a754f510c534ca3b10ff36ab743042d223b))
* return a provider from workspace scope and report kinds it cannot carry there ([9cd882e](https://github.com/BeppeTemp/cartographer/commit/9cd882e05608e09dc7352cec88cabe1f3631583d))
* say the cells a plugin provider loses at resolution ([7038054](https://github.com/BeppeTemp/cartographer/commit/7038054ab3bea347f91cf90efb020169607baf5b)), closes [#1790](https://github.com/BeppeTemp/cartographer/issues/1790)
* secrets paths are tested in canonical form at secret_refs, secrets_source and secret_set ([77760ef](https://github.com/BeppeTemp/cartographer/commit/77760ef4aae80258951b215cc5ba1a00c5ece2a0))
* setup keeps bound agents' KBs, passes the service URL, waits for the KBs and exits 1 after a change ([#1605](https://github.com/BeppeTemp/cartographer/issues/1605)) ([1c102f0](https://github.com/BeppeTemp/cartographer/commit/1c102f096a838c4ca2f6d8f3147bd59b6701a92a))
* setup names only the agents its own connect left unwired ([3d8be09](https://github.com/BeppeTemp/cartographer/commit/3d8be09cb70f14dd9e9ba88e0e8a4bb20d04a52e)), closes [#1757](https://github.com/BeppeTemp/cartographer/issues/1757)
* SSH failures are classified before the remedy line ([37e2e92](https://github.com/BeppeTemp/cartographer/commit/37e2e92ae5abc04aa8c38a62d6e9e08a001a518d))
* status says why a pull failed after a healthy /health, doctor owns only the entries reconnect removes ([#1600](https://github.com/BeppeTemp/cartographer/issues/1600)) ([d284c5c](https://github.com/BeppeTemp/cartographer/commit/d284c5c267c58989a7be5bb287d87c2b94c351bb))
* sync checks a workspace binding's recorded remote before it writes ([#1621](https://github.com/BeppeTemp/cartographer/issues/1621)) ([e931ea2](https://github.com/BeppeTemp/cartographer/commit/e931ea246695a24d34eb608ac5bf5eba5519e1f8))
* sync, connect and status name the artifacts the server left out ([9b946d1](https://github.com/BeppeTemp/cartographer/commit/9b946d11cef34f2459b6cfdb9e7baea6e4faa077)), closes [#1775](https://github.com/BeppeTemp/cartographer/issues/1775)
* sync, upgrade-repair and import reject a positional argument ([#1548](https://github.com/BeppeTemp/cartographer/issues/1548)) ([05aac27](https://github.com/BeppeTemp/cartographer/commit/05aac27e63747788a8fecccf4b8804f0a817d718))
* tests no longer write the developer's real derived bindings ([#1606](https://github.com/BeppeTemp/cartographer/issues/1606)) ([5499742](https://github.com/BeppeTemp/cartographer/commit/5499742edd3e9cd848959abeed5527432af37ea7))
* the bridge sends the negotiated protocol version, bounds stdin and drops the global timeout ([#1566](https://github.com/BeppeTemp/cartographer/issues/1566)) ([24ec42a](https://github.com/BeppeTemp/cartographer/commit/24ec42a6705b97ff233f71bc16f0760e7d9a776e))
* the CLI skill is part of the client's embedded bundle ([46aabf3](https://github.com/BeppeTemp/cartographer/commit/46aabf372445de4e5c8ac39331769d7dd88528e8)), closes [#1774](https://github.com/BeppeTemp/cartographer/issues/1774)
* the client file and state keep links, modes and what cannot be rebuilt ([#1536](https://github.com/BeppeTemp/cartographer/issues/1536)) ([b8b251e](https://github.com/BeppeTemp/cartographer/commit/b8b251e3a34e148ead0802e7de1d82781056f445))
* the dashboard shows pending approvals for every kind, dead client helpers removed, doctor diagnoses symlinked workspace projections ([#1647](https://github.com/BeppeTemp/cartographer/issues/1647)) ([f43638e](https://github.com/BeppeTemp/cartographer/commit/f43638e5d23330068ca8662c0d9c5904d21573be))
* the dashboard's connect no longer prints under the inline frame ([cb06426](https://github.com/BeppeTemp/cartographer/commit/cb0642655ae746d0eb86873be0c40a1ff9bc2a16)), closes [#1713](https://github.com/BeppeTemp/cartographer/issues/1713)
* the plugin update diff shows both tree digests when the versions are equal ([01ed452](https://github.com/BeppeTemp/cartographer/commit/01ed4522c6cfae7665611799fc488db4ddd73f2d))
* the restart hint after connect names only providers with an MCP entry ([96787a3](https://github.com/BeppeTemp/cartographer/commit/96787a3a9b123b11ddfb7fa1c630ecb941e6d2da)), closes [#1786](https://github.com/BeppeTemp/cartographer/issues/1786) [#1787](https://github.com/BeppeTemp/cartographer/issues/1787)
* the secret mask of the settings report and of the server's scrub know the flat token key of a client that predates the groups ([fd1f9c0](https://github.com/BeppeTemp/cartographer/commit/fd1f9c098657c84291b099805214ce73be8ad04f))
* the tray tick runs no scheduler command ([#1515](https://github.com/BeppeTemp/cartographer/issues/1515)) ([e049a0a](https://github.com/BeppeTemp/cartographer/commit/e049a0ad89820cf92da5daccdcd0cd6b56f68bd9))
* the usage scan reads Kiro V3 transcripts ([ed7f02d](https://github.com/BeppeTemp/cartographer/commit/ed7f02de9e05623de987ac1d0a709c2b2a79e2e3)), closes [#1716](https://github.com/BeppeTemp/cartographer/issues/1716)
* the web Settings view, the messages and the report name the grouped keys and read the flat ones of an older client ([0733c14](https://github.com/BeppeTemp/cartographer/commit/0733c14866843b1ec51949b43d54acf055d6fac6))
* tray log once per error, macOS single instance, no double-click action ([#1527](https://github.com/BeppeTemp/cartographer/issues/1527)) ([c7c602e](https://github.com/BeppeTemp/cartographer/commit/c7c602e4e76ad4a914d09a8ca63cba7ff6c6f7d6))
* two small corrections: client lock message, sync_apply shared section ([#1579](https://github.com/BeppeTemp/cartographer/issues/1579)) ([4263fca](https://github.com/BeppeTemp/cartographer/commit/4263fca4bfd0b77eecd961d11a280e4027c936fb))
* usage scan off the session-start path, Codex fields and trust, managed hash repair, emitters and agent detection ([#1623](https://github.com/BeppeTemp/cartographer/issues/1623)) ([217acd7](https://github.com/BeppeTemp/cartographer/commit/217acd737a86973d9d15822bec5290d4483ba8ff))
* user-shared files are written atomically and only when they changed ([#1569](https://github.com/BeppeTemp/cartographer/issues/1569)) ([5f6e02a](https://github.com/BeppeTemp/cartographer/commit/5f6e02adca188103c207b423a12f8d0006163ad2))
* warn about missing git at install, restart desktop agents properly ([#1470](https://github.com/BeppeTemp/cartographer/issues/1470)) ([ae3b261](https://github.com/BeppeTemp/cartographer/commit/ae3b261a98afb09eea765381e7e7671a9dbf19cd))
* Win32 pointers stay alive across the tray's calls ([#1523](https://github.com/BeppeTemp/cartographer/issues/1523)) ([d134150](https://github.com/BeppeTemp/cartographer/commit/d1341503ab4072af7767a7216f8143cd9d8840f4))


### Server & KB

#### Features

* Moved takes a * segment that stands for every key the document holds there ([0733c14](https://github.com/BeppeTemp/cartographer/commit/0733c14866843b1ec51949b43d54acf055d6fac6))
* Schema.Reorder and the Registry fields Reorder, ReorderOnMove and Order write the keys of a settings document in table order ([2ddda00](https://github.com/BeppeTemp/cartographer/commit/2ddda00fe2ca10b273d4cec6a8b79b509047aa86))

#### Bug Fixes

* --restart acts whatever /health says, hints quote paths, kb talks to the local service ([#1593](https://github.com/BeppeTemp/cartographer/issues/1593)) ([01adbb8](https://github.com/BeppeTemp/cartographer/commit/01adbb882c84d59e1d6b9e5c9af25e342f8f3420))
* a busy KB lock is never reclaimed ([#1547](https://github.com/BeppeTemp/cartographer/issues/1547)) ([6b644e5](https://github.com/BeppeTemp/cartographer/commit/6b644e55d4104a50a0a0cfd5927b691cee266843))
* a curated index conflict keeps both sides ([#1574](https://github.com/BeppeTemp/cartographer/issues/1574)) ([e169c24](https://github.com/BeppeTemp/cartographer/commit/e169c24d82f715585c09bc15ac94de1bf032fcea))
* a git failure is no longer read as absent or nothing to commit ([#1562](https://github.com/BeppeTemp/cartographer/issues/1562)) ([6a6c433](https://github.com/BeppeTemp/cartographer/commit/6a6c43364b8dc10b663bc52e39ff0d74e732c9b2))
* a rebase conflict on a non-concept file is registered ([#1563](https://github.com/BeppeTemp/cartographer/issues/1563)) ([ec821bf](https://github.com/BeppeTemp/cartographer/commit/ec821bf179c3fe5dc4db358cceff5881191c6e4f))
* a remote URL's credentials never reach error text or logs ([#1619](https://github.com/BeppeTemp/cartographer/issues/1619)) ([afd8df3](https://github.com/BeppeTemp/cartographer/commit/afd8df32e120bc0582490dad0f580ce2aec5402a))
* a skill description in a block scalar is read from the strict YAML map ([#1567](https://github.com/BeppeTemp/cartographer/issues/1567)) ([38d450e](https://github.com/BeppeTemp/cartographer/commit/38d450e2895e48d7916e136acbfbba8101cd3976))
* author the initial commit with the operator's git identity ([#1473](https://github.com/BeppeTemp/cartographer/issues/1473)) ([8e19c56](https://github.com/BeppeTemp/cartographer/commit/8e19c56519423ab2557957ffc97b4fd02cf395e3))
* bundle-relative links resolve from the KB root ([#1552](https://github.com/BeppeTemp/cartographer/issues/1552)) ([993af97](https://github.com/BeppeTemp/cartographer/commit/993af972487aa7b10c288f366ec31ddfaf4f066f))
* every network git command is bounded by its deadline ([#1568](https://github.com/BeppeTemp/cartographer/issues/1568)) ([c82a72e](https://github.com/BeppeTemp/cartographer/commit/c82a72eb5975f1a32e0a5487cda9f4101a293a86))
* git commands ignore inherited repository variables, take file names literally and switch branches after the end-of-options marker ([#1628](https://github.com/BeppeTemp/cartographer/issues/1628)) ([4b23669](https://github.com/BeppeTemp/cartographer/commit/4b23669b3152f85be17f15db4709be35a52b8c95))
* import keeps existing concepts, numbers colliding slugs, reads .MD, reindexes only a mounted KB ([#1589](https://github.com/BeppeTemp/cartographer/issues/1589)) ([20b5786](https://github.com/BeppeTemp/cartographer/commit/20b5786a9a1e62e3824e14a11e0c323d87e57439))
* log entries stay inside their entry, and a rewritten file keeps its mode ([#1630](https://github.com/BeppeTemp/cartographer/issues/1630)) ([5485356](https://github.com/BeppeTemp/cartographer/commit/548535608bc4ec2abad2ce49e42dc9415f460779))
* map descriptors are built and read strictly, moves keep source citations, a resolved Contradiction is not silently re-resolved ([#1643](https://github.com/BeppeTemp/cartographer/issues/1643)) ([58f20dc](https://github.com/BeppeTemp/cartographer/commit/58f20dc7a3b58efa380737322d02bb59f901ea96))
* map_update and concept_batch leave no partial writes, graph walk without duplicates or hidden directories, CRLF concepts expand correctly, ids portable across filesystems ([#1615](https://github.com/BeppeTemp/cartographer/issues/1615)) ([30a6955](https://github.com/BeppeTemp/cartographer/commit/30a69555e565fbf54ef71aa1abda5b93526483f0))
* non-ASCII and odd paths come back intact from four gitx listings ([#1578](https://github.com/BeppeTemp/cartographer/issues/1578)) ([471df81](https://github.com/BeppeTemp/cartographer/commit/471df81a1adf837a15b96388b763d74ec3fee365))
* only yaml and json secret files are read, and sops decrypts the bytes that were checked ([#1624](https://github.com/BeppeTemp/cartographer/issues/1624)) ([9ad1f7c](https://github.com/BeppeTemp/cartographer/commit/9ad1f7c7e7ea1bc5d774fb051996fd72a0907f96))
* rename moves the KB's credential files, rename and unmount take the KB lock ([#1597](https://github.com/BeppeTemp/cartographer/issues/1597)) ([f2791c0](https://github.com/BeppeTemp/cartographer/commit/f2791c04e91bca6dcd3cce1ca688a09fe3c945ae))
* server state files under the KB are never opened through a link ([296ed4e](https://github.com/BeppeTemp/cartographer/commit/296ed4e2a499987668da66be5f903672b5898f43))
* the CommitGate read test no longer depends on wall-clock timing ([7971ec7](https://github.com/BeppeTemp/cartographer/commit/7971ec742fe75eb4564353ff202fd26dc02ae89e)), closes [#1729](https://github.com/BeppeTemp/cartographer/issues/1729)
* the frontmatter parser reads keys, block scalars, comments and BOM as YAML does ([#1558](https://github.com/BeppeTemp/cartographer/issues/1558)) ([04e194d](https://github.com/BeppeTemp/cartographer/commit/04e194d80dff4263e3321a55032e7ef175bf63b2))
* the KB process lock file is never opened through a link ([296ed4e](https://github.com/BeppeTemp/cartographer/commit/296ed4e2a499987668da66be5f903672b5898f43))
* the KB token helper is the only git credential consulted, a cached repo path must still be that repository, repair commits are recognised by subject, duplicate token values are refused ([#1638](https://github.com/BeppeTemp/cartographer/issues/1638)) ([dcb9764](https://github.com/BeppeTemp/cartographer/commit/dcb97642dc74d208b196af8fc082f4ed156cef5f))
* writeFileAtomic is durable and its orphan temp files are junk ([#1576](https://github.com/BeppeTemp/cartographer/issues/1576)) ([767a6d2](https://github.com/BeppeTemp/cartographer/commit/767a6d2b5a3e118212201e7a6675f1865bfcdf9d))


### General

#### Features

* **deps:** take go.starlark.net, confined to internal/plugin/star ([6777c03](https://github.com/BeppeTemp/cartographer/commit/6777c031045bd621cae40e01caa2bbc744fc876f))

#### Bug Fixes

* a conventional line after a feat or fix line is a header, not a wrap ([3261dc0](https://github.com/BeppeTemp/cartographer/commit/3261dc0db991f873df9ea3fc39240946ee5c1e02)), closes [#1762](https://github.com/BeppeTemp/cartographer/issues/1762)
* **docs:** the sync page states the name and path rules and the escaping of server text ([c27dc6d](https://github.com/BeppeTemp/cartographer/commit/c27dc6d6e40dd966b83689d2de26f6301f80c4b1))
* env booleans are strict and the settings view shows kbs[].branch ([#1537](https://github.com/BeppeTemp/cartographer/issues/1537)) ([ca2cf34](https://github.com/BeppeTemp/cartographer/commit/ca2cf34311fa58e772510a7f653ded5bb7a3ec88))
* kb unmount restores the aliases when the backup or the edit fails ([#1540](https://github.com/BeppeTemp/cartographer/issues/1540)) ([10b7d48](https://github.com/BeppeTemp/cartographer/commit/10b7d489836cf7569a9147f5deafee0f7eb9e641))
* plan a forge's initial commit as create, name GitLab's missing project ([#1472](https://github.com/BeppeTemp/cartographer/issues/1472)) ([285b4ff](https://github.com/BeppeTemp/cartographer/commit/285b4ffde69fc7ff4fc5315fe22c0654047685ac))
* settings comments of earlier releases are recognised and refreshed, and render is idempotent ([#1534](https://github.com/BeppeTemp/cartographer/issues/1534)) ([7bbfb94](https://github.com/BeppeTemp/cartographer/commit/7bbfb94a3c961b14ce8a89ce82363a75177e2136))
* the server config is edited atomically and keeps the operator's layout ([#1530](https://github.com/BeppeTemp/cartographer/issues/1530)) ([703c281](https://github.com/BeppeTemp/cartographer/commit/703c28179f45b101b2f8deaba1d81dbae4e826cc))


### Performance Improvements

* **client:** serve flushes pending pushes in parallel, doctor probes the server once ([#1641](https://github.com/BeppeTemp/cartographer/issues/1641)) ([e0e12ff](https://github.com/BeppeTemp/cartographer/commit/e0e12ffbdbee2ad64a29bebbe003284ee11ffc7b))
* **dev:** the gate builds only race-test packages under -race, and the fast tier and the Windows leg run less ([89d4a10](https://github.com/BeppeTemp/cartographer/commit/89d4a10f3b31272896343594103fa69c44f05150))
* **kb:** a `search` on the persisted index computes `snippet()` only ([f34a79f](https://github.com/BeppeTemp/cartographer/commit/f34a79f38a9b06884fa22a9f3e4b987903594e50))
* **kb:** FTS snippets only for the final ids, FTS update and delete stop scanning the table ([#1640](https://github.com/BeppeTemp/cartographer/issues/1640)) ([f34a79f](https://github.com/BeppeTemp/cartographer/commit/f34a79f38a9b06884fa22a9f3e4b987903594e50))
* **lint:** lint recomputes nothing per entry and stops growing with history and journal size ([#1644](https://github.com/BeppeTemp/cartographer/issues/1644)) ([fbf1ad3](https://github.com/BeppeTemp/cartographer/commit/fbf1ad3ec127b101bd821cf5eeba4148968b9862))
* **mcp:** a search reconciles, ranks and filters archived once per request ([#1586](https://github.com/BeppeTemp/cartographer/issues/1586)) ([aee0891](https://github.com/BeppeTemp/cartographer/commit/aee0891a41e7bedbf5e3f5870a288b2426788ab8))
* **mcp:** collection tools share one visibility memo, overview and scoped lists read less ([#1591](https://github.com/BeppeTemp/cartographer/issues/1591)) ([7df4bdb](https://github.com/BeppeTemp/cartographer/commit/7df4bdb70d407b1aebbd8497da22202233e4a3ca))
* **mcp:** concept_move mentions scan, one lint-inputs stamp per kb_status, ReadCost and CommitGate read less, concept_read(rev) ancestry ([#1645](https://github.com/BeppeTemp/cartographer/issues/1645)) ([fd73124](https://github.com/BeppeTemp/cartographer/commit/fd7312488bf8ddfdc51f315c2426acaca78c3a33))

## [0.27.3](https://github.com/BeppeTemp/cartographer/compare/v0.27.2...v0.27.3) (2026-11-02)


### General

#### Bug Fixes

* restore the features 0.27.2 dropped from 0.27.1 ([#1459](https://github.com/BeppeTemp/cartographer/issues/1459)) ([e4b8411](https://github.com/BeppeTemp/cartographer/commit/e4b8411bcdb27502621b5b1d332c1c402a058c4f))

## [0.27.2](https://github.com/BeppeTemp/cartographer/compare/v0.27.0...v0.27.2) (2026-11-01)


### MCP tools

#### Bug Fixes

* a read-only session no longer hangs when subscriptions/listen is the first message ([#1368](https://github.com/BeppeTemp/cartographer/issues/1368)) ([7944fed](https://github.com/BeppeTemp/cartographer/commit/7944fed3938cc9650ba4d340b6745edc1950dd9f))
* concept_batch deletes an expanded concept with its satellites in one commit ([#1367](https://github.com/BeppeTemp/cartographer/issues/1367)) ([a795878](https://github.com/BeppeTemp/cartographer/commit/a7958787c9b3ed9f9be1b5bc48a5bfa0ee2324d0))
* search returns 20 hits with related again and no longer steers agents to section reads ([#1375](https://github.com/BeppeTemp/cartographer/issues/1375)) ([336b6bb](https://github.com/BeppeTemp/cartographer/commit/336b6bb25f32282a940d71147d497fcab42fd132))
* serve over stdio answers what it read before EOF ([#1457](https://github.com/BeppeTemp/cartographer/issues/1457)) ([5cefd46](https://github.com/BeppeTemp/cartographer/commit/5cefd46fc3e26fc129d0fc031845bbdc56d53c81))
* source_register gate advice follows the findings it refuses ([#1387](https://github.com/BeppeTemp/cartographer/issues/1387)) ([754ab80](https://github.com/BeppeTemp/cartographer/commit/754ab804a545fb8cbdaab3be60fce15ef4f2d12e))


### Lint & repair

#### Bug Fixes

* count a Source locator's placeholders as citations ([#1361](https://github.com/BeppeTemp/cartographer/issues/1361)) ([4dbdda5](https://github.com/BeppeTemp/cartographer/commit/4dbdda53b4f0e555dcbad7a5b71b0fd09a3d116b))
* journal pages do not count toward repeated_fact ([#1426](https://github.com/BeppeTemp/cartographer/issues/1426)) ([f66823c](https://github.com/BeppeTemp/cartographer/commit/f66823c782f39d19f1faeda7bf89f8fd10ac41a0))
* missing_value_contract skips commit-SHA fields ([#1388](https://github.com/BeppeTemp/cartographer/issues/1388)) ([e2f60d2](https://github.com/BeppeTemp/cartographer/commit/e2f60d246cabadaaaf76079260c87e91af6bee8e))
* name the required type in the digest_missing message ([#1366](https://github.com/BeppeTemp/cartographer/issues/1366)) ([2e08fad](https://github.com/BeppeTemp/cartographer/commit/2e08fadde2fd05cb7a22384dcc273915b2e17166))
* recognise asset links with spaces in the filename as citations ([#1362](https://github.com/BeppeTemp/cartographer/issues/1362)) ([a17e311](https://github.com/BeppeTemp/cartographer/commit/a17e3118b452d8e101de06f479883f0f800161dd))
* repeated_fact compares whole lines, code spans included ([#1410](https://github.com/BeppeTemp/cartographer/issues/1410)) ([aa94a6e](https://github.com/BeppeTemp/cartographer/commit/aa94a6ea333561f81c3133054104a413f82e61cb))


### Client & CLI

#### Bug Fixes

* report a bridge entry whose binary moved as drift in status ([#1364](https://github.com/BeppeTemp/cartographer/issues/1364)) ([c09a650](https://github.com/BeppeTemp/cartographer/commit/c09a6503e7248a8d74c35418ebd1a77b31409f58))
* sync -dry-run no longer reports the generated SOURCE.env as pruned ([#1363](https://github.com/BeppeTemp/cartographer/issues/1363)) ([ac22264](https://github.com/BeppeTemp/cartographer/commit/ac22264f70aec02441ef0243cfb2375885819a0c))
* the update notice waits until the user's channel can install the release ([#1351](https://github.com/BeppeTemp/cartographer/issues/1351)) ([fb8aa96](https://github.com/BeppeTemp/cartographer/commit/fb8aa96f721cb57e1e2c10be42bbc43878379c09))


### Server & KB

#### Bug Fixes

* keep junk files out of server commits and let kb_repair untrack them ([#1396](https://github.com/BeppeTemp/cartographer/issues/1396)) ([d584bf2](https://github.com/BeppeTemp/cartographer/commit/d584bf2d7b56dbf3be69562f117239775a76ebe7))
* remove the emptied directory when deleting an expanded concept ([#1365](https://github.com/BeppeTemp/cartographer/issues/1365)) ([b1a0ddf](https://github.com/BeppeTemp/cartographer/commit/b1a0ddf004748dea071972a5170ac78be95ef19e))


### General

#### Bug Fixes

* Discussions are off, an idea is an issue and the FAQ is in the docs ([#1425](https://github.com/BeppeTemp/cartographer/issues/1425)) ([a277561](https://github.com/BeppeTemp/cartographer/commit/a277561ac4face74306bfeae0e5386d5d6fe3acd))
* the MCP Registry entry launches a stdio server ([#1456](https://github.com/BeppeTemp/cartographer/issues/1456)) ([b6ccb59](https://github.com/BeppeTemp/cartographer/commit/b6ccb598255e5b6150a17578c2029dc1539abcf2))

## [0.27.0](https://github.com/BeppeTemp/cartographer/compare/v0.26.1...v0.27.0) (2026-10-28)


### Atlas

#### Bug Fixes

* masked secret values no longer wrap one bullet per line ([#1307](https://github.com/BeppeTemp/cartographer/issues/1307)) ([fcc2ba7](https://github.com/BeppeTemp/cartographer/commit/fcc2ba7470f9f03789ee57e14f1a814f4478dea4))
* no Pre-release badge in the release list ([#1341](https://github.com/BeppeTemp/cartographer/issues/1341)) ([f4b52e0](https://github.com/BeppeTemp/cartographer/commit/f4b52e0aba43d205915789ab4a1eddd34f01fd07))


### MCP tools

#### Features

* access=read-min, a minimal read-only tool profile for agents that only read ([#1216](https://github.com/BeppeTemp/cartographer/issues/1216)) ([29ef6ea](https://github.com/BeppeTemp/cartographer/commit/29ef6ea1f7f96be99fb9e4568ca39af6428325d9))
* agents can add a secret to a KB ([#1227](https://github.com/BeppeTemp/cartographer/issues/1227)) ([783f979](https://github.com/BeppeTemp/cartographer/commit/783f979af685a43077d0b0b4c244e422aca1494c))
* concept_move reports the mentions of the old ID that are not links ([#1212](https://github.com/BeppeTemp/cartographer/issues/1212)) ([0af899a](https://github.com/BeppeTemp/cartographer/commit/0af899acb12712edbd0053a0459b73842a71a4db))
* lighter tool results: compact JSON, search limit 8 without related, no frontmatter_raw by default ([#1219](https://github.com/BeppeTemp/cartographer/issues/1219)) ([5d63168](https://github.com/BeppeTemp/cartographer/commit/5d63168423707d30bf354efa0703e7d1004b0af9))
* search names the section that matched and flags the pages read whole ([#1228](https://github.com/BeppeTemp/cartographer/issues/1228)) ([bff77a7](https://github.com/BeppeTemp/cartographer/commit/bff77a732fbf01fa0e27402b62fc2a97f2ced538))
* source_register provides the source template and declares it on a Source-only map ([#1215](https://github.com/BeppeTemp/cartographer/issues/1215)) ([cd8cd7b](https://github.com/BeppeTemp/cartographer/commit/cd8cd7b844e883004d8d932ce840d07066788fea))

#### Bug Fixes

* a bad line on stdio no longer ends the session ([#1308](https://github.com/BeppeTemp/cartographer/issues/1308)) ([a5322a2](https://github.com/BeppeTemp/cartographer/commit/a5322a2f9aa3b5b0fc955eeec7f39b408952bb1e))
* clearer refusals for malformed tools/call, Atlas limits, secret_set path and secrets_on_non_service ([#1312](https://github.com/BeppeTemp/cartographer/issues/1312)) ([7819413](https://github.com/BeppeTemp/cartographer/commit/7819413524c2e6a109dc248eaea6f17c004e0c7e))
* cold index rebuild back in line with v0.26.1, and gen --help prints usage ([#1334](https://github.com/BeppeTemp/cartographer/issues/1334)) ([01ca7c1](https://github.com/BeppeTemp/cartographer/commit/01ca7c110cf23b36afbaf42a1bf11799e7aab4c1))
* concept_batch gains a delete operation and an empty list is [] never null ([#1333](https://github.com/BeppeTemp/cartographer/issues/1333)) ([6df1c76](https://github.com/BeppeTemp/cartographer/commit/6df1c760d5356f97c65693f55f9e3125a513b98e))
* map tools — map alias, shared response keys, clearer errors ([#1209](https://github.com/BeppeTemp/cartographer/issues/1209)) ([0687e15](https://github.com/BeppeTemp/cartographer/commit/0687e15958c2e0b1c029d82c1b0fc9d3a8fa6c34))
* one strict-type rule on every write tool ([#1319](https://github.com/BeppeTemp/cartographer/issues/1319)) ([e84ba54](https://github.com/BeppeTemp/cartographer/commit/e84ba54060bb9ae7c9930773bbcb871afbb2d7d4))
* protocol errors as JSON-RPC, unknown arguments refused, read-tool output clarified ([#1296](https://github.com/BeppeTemp/cartographer/issues/1296)) ([a144656](https://github.com/BeppeTemp/cartographer/commit/a144656c727c09e8f1ba66522528be6833e3eb3b))
* refuse nested frontmatter values instead of writing them as text ([#1320](https://github.com/BeppeTemp/cartographer/issues/1320)) ([ca7b024](https://github.com/BeppeTemp/cartographer/commit/ca7b0247a5729a4adf92ef2650f7090138158dc4))
* secrets_source resolves as the list lint enforces ([#1330](https://github.com/BeppeTemp/cartographer/issues/1330)) ([50201ff](https://github.com/BeppeTemp/cartographer/commit/50201ff7a72106df8dab9259c2063d8850c752a3))


### Lint & repair

#### Features

* checks for undated waits, retired supersession links and missing digests ([#1231](https://github.com/BeppeTemp/cartographer/issues/1231)) ([a06b365](https://github.com/BeppeTemp/cartographer/commit/a06b365a08b7293184fedb9bc0807639537b18e6))
* facet_sprawl proposes a closed tags vocabulary and kb_repair converges lists ([#1255](https://github.com/BeppeTemp/cartographer/issues/1255)) ([1358c2a](https://github.com/BeppeTemp/cartographer/commit/1358c2a3250fa841a7b6f8f0ce310151a9829098))
* flag secrets pasted into concepts ([f1421fa](https://github.com/BeppeTemp/cartographer/commit/f1421fa2d3abd3dccf39a855ead4e6a7c37e2dc0))
* flag secrets pasted into concepts ([#1265](https://github.com/BeppeTemp/cartographer/issues/1265)) ([f1421fa](https://github.com/BeppeTemp/cartographer/commit/f1421fa2d3abd3dccf39a855ead4e6a7c37e2dc0))
* kb_review kinds lesson_unpromoted and index_unclassified ([#1222](https://github.com/BeppeTemp/cartographer/issues/1222)) ([3e8cf72](https://github.com/BeppeTemp/cartographer/commit/3e8cf72b18094bbe2482b1f6fb3be6978f2582f6))
* lint and review messages say the way out ([#1214](https://github.com/BeppeTemp/cartographer/issues/1214)) ([cb6dc97](https://github.com/BeppeTemp/cartographer/commit/cb6dc97f9170812342bd8bd7a9ebff5820ac455e))
* template_extra_section names the ways out, template_proposal proposes open_sections ([#1218](https://github.com/BeppeTemp/cartographer/issues/1218)) ([4652476](https://github.com/BeppeTemp/cartographer/commit/4652476964371a7e18d618b76bd8c213bfee9192))

#### Bug Fixes

* content checks skip verbatim external documents and remote shell blocks ([#1248](https://github.com/BeppeTemp/cartographer/issues/1248)) ([09d4c91](https://github.com/BeppeTemp/cartographer/commit/09d4c915251d698273f917b742c4b832658f4229)), closes [#1195](https://github.com/BeppeTemp/cartographer/issues/1195)
* link_to_retired no longer flags links to archived journal entries ([#1244](https://github.com/BeppeTemp/cartographer/issues/1244)) ([d5685f5](https://github.com/BeppeTemp/cartographer/commit/d5685f5bbfecb84deca9e7776703e69c1cd6d185)), closes [#1193](https://github.com/BeppeTemp/cartographer/issues/1193)
* repeated_fact skips the archival banner of archived entries ([#1245](https://github.com/BeppeTemp/cartographer/issues/1245)) ([e12aa28](https://github.com/BeppeTemp/cartographer/commit/e12aa2874b31fbbb337c5b13c4d43846fd1026b9)), closes [#1194](https://github.com/BeppeTemp/cartographer/issues/1194)
* template proposals can be adopted: open bodies, standard required fields, one item per map ([#1253](https://github.com/BeppeTemp/cartographer/issues/1253)) ([37c9f5d](https://github.com/BeppeTemp/cartographer/commit/37c9f5d46ccdf9511b79a4136789726f4b858f07)), closes [#1196](https://github.com/BeppeTemp/cartographer/issues/1196)
* work_list skips a page whose frontmatter does not parse ([#1226](https://github.com/BeppeTemp/cartographer/issues/1226)) ([f3cc7e0](https://github.com/BeppeTemp/cartographer/commit/f3cc7e098aa6280f4c3e65452a6e532efe039283))


### Client & CLI

#### Features

* the managed instructions block is brief by default ([#1210](https://github.com/BeppeTemp/cartographer/issues/1210)) ([746b801](https://github.com/BeppeTemp/cartographer/commit/746b80144e1b61126fd8c3034672db2699e6c01d))
* workspace bind codex --trust records the folder as trusted, on request ([#1208](https://github.com/BeppeTemp/cartographer/issues/1208)) ([d84de89](https://github.com/BeppeTemp/cartographer/commit/d84de89fa2800b7ebac9db0ede97f5c6fee6ff0a))

#### Bug Fixes

* a derived binding registers Claude Code hooks in settings.local.json ([#1247](https://github.com/BeppeTemp/cartographer/issues/1247)) ([c2af2a1](https://github.com/BeppeTemp/cartographer/commit/c2af2a1dc09f25eaadefa4ef71828b00daf45b06)), closes [#1198](https://github.com/BeppeTemp/cartographer/issues/1198)
* a development build no longer reports its own base release as an update ([#1221](https://github.com/BeppeTemp/cartographer/issues/1221)) ([2e925f1](https://github.com/BeppeTemp/cartographer/commit/2e925f1ea6480a8450ed84b40932552f0e239975))
* a sync that changes nothing leaves the lockfile byte-identical ([#1243](https://github.com/BeppeTemp/cartographer/issues/1243)) ([2302d54](https://github.com/BeppeTemp/cartographer/commit/2302d549f80463b40448f44c1c569c5105764c38)), closes [#1235](https://github.com/BeppeTemp/cartographer/issues/1235)
* CLI validation, help exit codes and quiet start-up for normal situations ([#1291](https://github.com/BeppeTemp/cartographer/issues/1291)) ([a468adc](https://github.com/BeppeTemp/cartographer/commit/a468adc84b04e05738b3aeb48ea33d86e6d78ee8))
* disconnect cleans workspace projections, sync skips unchanged instructions blocks ([#1331](https://github.com/BeppeTemp/cartographer/issues/1331)) ([4b56825](https://github.com/BeppeTemp/cartographer/commit/4b568253bfd44bf86eb8d596f54ec879aa4b87a4))
* positional anywhere, honest sync dry-run, clean disconnect, signature errors ([#1295](https://github.com/BeppeTemp/cartographer/issues/1295)) ([8ac9f63](https://github.com/BeppeTemp/cartographer/commit/8ac9f63ac625febe99d4859a6d89e44d910f5a94))
* report MCP entry write only when changed and deduplicate ([b1c5b24](https://github.com/BeppeTemp/cartographer/commit/b1c5b241b8cf87dcffacf39f658ab44526965fdc))
* report MCP entry write only when changed and deduplicate instructions prune ([#1177](https://github.com/BeppeTemp/cartographer/issues/1177)) ([b1c5b24](https://github.com/BeppeTemp/cartographer/commit/b1c5b241b8cf87dcffacf39f658ab44526965fdc))
* shorten the routed kb clause of the instructions block ([#1251](https://github.com/BeppeTemp/cartographer/issues/1251)) ([187a682](https://github.com/BeppeTemp/cartographer/commit/187a6829504169e84c59611351c315a909ffb804)), closes [#1246](https://github.com/BeppeTemp/cartographer/issues/1246)
* status hook file, connect-migrated config, kb list without data dir, workspace bind refusal ([#1309](https://github.com/BeppeTemp/cartographer/issues/1309)) ([3a9d4fb](https://github.com/BeppeTemp/cartographer/commit/3a9d4fb390d5343d10524740081cad716b4bb9dc))
* sync -dry-run previews the one-time approval migration ([#1234](https://github.com/BeppeTemp/cartographer/issues/1234)) ([17f62f9](https://github.com/BeppeTemp/cartographer/commit/17f62f9afcb7eba1dc34428137149a9d8b917333)), closes [#1176](https://github.com/BeppeTemp/cartographer/issues/1176)
* the instructions block converges and status reports no false drift ([#1225](https://github.com/BeppeTemp/cartographer/issues/1225)) ([3a499d1](https://github.com/BeppeTemp/cartographer/commit/3a499d1648eabca5ced9ec3c107a31bb411f670d))
* the sync revision summary covers workspace projections ([#1242](https://github.com/BeppeTemp/cartographer/issues/1242)) ([6f7f3ec](https://github.com/BeppeTemp/cartographer/commit/6f7f3ec9540b4e467e8f406907a628fda075afa9)), closes [#1233](https://github.com/BeppeTemp/cartographer/issues/1233)
* workspace sync lines are printable and the exclude block covers hook companions ([#1230](https://github.com/BeppeTemp/cartographer/issues/1230)) ([360f9b3](https://github.com/BeppeTemp/cartographer/commit/360f9b32a47e067dd1ca51edc2541e1475271452))
* write OpenCode's global MCP entry to ~/.config/opencode/opencode.json ([#1240](https://github.com/BeppeTemp/cartographer/issues/1240)) ([f1d53e7](https://github.com/BeppeTemp/cartographer/commit/f1d53e79c037c0850507e2f860388fc2e7246ee0)), closes [#1172](https://github.com/BeppeTemp/cartographer/issues/1172)


### Server & KB

#### Bug Fixes

* cap the whole concept file and gate source_register ([#1311](https://github.com/BeppeTemp/cartographer/issues/1311)) ([ddad261](https://github.com/BeppeTemp/cartographer/commit/ddad2610924eb8b20338ee287ecdc13e0bee26da))
* format last_sync_in_at in UTC in kb_status and sync_status ([#1178](https://github.com/BeppeTemp/cartographer/issues/1178)) ([c8e0735](https://github.com/BeppeTemp/cartographer/commit/c8e07355b64c2d311ee89aac2408357000eb993d)), closes [#1170](https://github.com/BeppeTemp/cartographer/issues/1170)
* silent-remote fetch test tolerates a slow Windows runner ([#1344](https://github.com/BeppeTemp/cartographer/issues/1344)) ([445b174](https://github.com/BeppeTemp/cartographer/commit/445b174656b9ab3167212a3cdec3964e99d5aae0))
* sops create resolves a symlinked KB root ([#1338](https://github.com/BeppeTemp/cartographer/issues/1338)) ([3bf5135](https://github.com/BeppeTemp/cartographer/commit/3bf5135432165b0f4db079a36d3342ecc98d5c0a))
* sqlindex path test runs on Windows ([#1342](https://github.com/BeppeTemp/cartographer/issues/1342)) ([9367a69](https://github.com/BeppeTemp/cartographer/commit/9367a69b4837458dbc4d2189153b668040bd2d58))


### General

#### Features

* bundled cartographer-feedback skill drafts bug and idea reports as prefilled URLs ([#1254](https://github.com/BeppeTemp/cartographer/issues/1254)) ([a3be264](https://github.com/BeppeTemp/cartographer/commit/a3be264adc3da517edba0b9a9a0864ebf9410680))

#### Bug Fixes

* a bootstrapping server is starting, not unreachable, and kb_status hints only what is shown ([#1310](https://github.com/BeppeTemp/cartographer/issues/1310)) ([80b869a](https://github.com/BeppeTemp/cartographer/commit/80b869a821deb820fbaea1fbe7c0ef5bbeef2693))
* align new KB settings, spare comment-only configs, exclude derived Claude files ([#1293](https://github.com/BeppeTemp/cartographer/issues/1293)) ([2b64012](https://github.com/BeppeTemp/cartographer/commit/2b640124bd67086bbb6df2a89b40c741f63ff0d3))
* canonical concept IDs at write time, validated conflict edits, exact concept history ([#1294](https://github.com/BeppeTemp/cartographer/issues/1294)) ([26f90b4](https://github.com/BeppeTemp/cartographer/commit/26f90b421f09e0de8087d543cbfad2f8763e4b21))
* concept writes no longer take quadratic time on large bodies ([#1290](https://github.com/BeppeTemp/cartographer/issues/1290)) ([f8d634d](https://github.com/BeppeTemp/cartographer/commit/f8d634d95e54c43eaa4800b5ba6190e1224ac8dc))
* connect names a rejected token or a bad pin instead of deferring as ([8145eaf](https://github.com/BeppeTemp/cartographer/commit/8145eafad896cea72c78c2e9ae9090f5dcb244a3))
* connect names a rejected token or a bad pin instead of deferring as unreachable ([#1306](https://github.com/BeppeTemp/cartographer/issues/1306)) ([8145eaf](https://github.com/BeppeTemp/cartographer/commit/8145eafad896cea72c78c2e9ae9090f5dcb244a3))
* secrets tools errors, names restriction and broken secret_refs ([#1292](https://github.com/BeppeTemp/cartographer/issues/1292)) ([cf7d0d3](https://github.com/BeppeTemp/cartographer/commit/cf7d0d312145d5e4491eb3cbadd98a8c3bf1f77d))
* service install waits for launchd to unload, upgrade-repair switches a foreign service binary ([#1332](https://github.com/BeppeTemp/cartographer/issues/1332)) ([b17b15d](https://github.com/BeppeTemp/cartographer/commit/b17b15d35ad19ee99695de313af5e3ae89ae562e))
* the server provisions only files git tracks in the KB ([#1335](https://github.com/BeppeTemp/cartographer/issues/1335)) ([f175a31](https://github.com/BeppeTemp/cartographer/commit/f175a31700df8685bff363caa9c0d15283f77f7a))


### Performance Improvements

* **mcp:** routed kb argument is a required string without enum ([#1211](https://github.com/BeppeTemp/cartographer/issues/1211)) ([0d27b77](https://github.com/BeppeTemp/cartographer/commit/0d27b776996fac2709586f430d5d6a4ea20bf395))

## [0.26.1](https://github.com/BeppeTemp/cartographer/compare/v0.26.0...v0.26.1) (2026-10-26)


### Client & CLI

#### Bug Fixes

* a workspace projection owns its artifacts, not the whole directory ([#1186](https://github.com/BeppeTemp/cartographer/issues/1186)) ([a207c4c](https://github.com/BeppeTemp/cartographer/commit/a207c4c405872d490eaa440342216fc2fedbe380))

## [0.26.0](https://github.com/BeppeTemp/cartographer/compare/v0.25.1...v0.26.0) (2026-10-23)


### ⚠ BREAKING CHANGES

* bundled skills get the cartographer- prefix, old names keep working ([#1059](https://github.com/BeppeTemp/cartographer/issues/1059))
* **client:** a non-loopback `http://` `server_url` is refused at the next `sync`/`connect`; use `https://` or `connect --allow-insecure-http`.

### Atlas

#### Features

* an empty Activity window shows a quiet notice in place of ([64f88d2](https://github.com/BeppeTemp/cartographer/commit/64f88d258455a043b1ae5d48eb09eafa6763893d))
* an open concept calms the network's breathing gradually and ([1788f7d](https://github.com/BeppeTemp/cartographer/commit/1788f7d776d65799541e49ecbc084e1cebb34a83))
* Artifacts in four tabs, Work and Activity reworked, history by day, loading shapes and settings polished ([#1057](https://github.com/BeppeTemp/cartographer/issues/1057)) ([1788f7d](https://github.com/BeppeTemp/cartographer/commit/1788f7d776d65799541e49ecbc084e1cebb34a83))
* loading shapes keep each page's header, controls, hero and ([1788f7d](https://github.com/BeppeTemp/cartographer/commit/1788f7d776d65799541e49ecbc084e1cebb34a83))
* retirements on the Activity timeline, quieter empty windows and a real sync badge ([#1146](https://github.com/BeppeTemp/cartographer/issues/1146)) ([64f88d2](https://github.com/BeppeTemp/cartographer/commit/64f88d258455a043b1ae5d48eb09eafa6763893d))
* Settings shows map values as tables, long values under ([1788f7d](https://github.com/BeppeTemp/cartographer/commit/1788f7d776d65799541e49ecbc084e1cebb34a83))
* the Activity journal is a log grouped by day, with line ([1788f7d](https://github.com/BeppeTemp/cartographer/commit/1788f7d776d65799541e49ecbc084e1cebb34a83))
* the Activity journal is drawn on the timeline rail, ([64f88d2](https://github.com/BeppeTemp/cartographer/commit/64f88d258455a043b1ae5d48eb09eafa6763893d))
* the Artifacts section has four tabs — Agent kit, ([1788f7d](https://github.com/BeppeTemp/cartographer/commit/1788f7d776d65799541e49ecbc084e1cebb34a83))
* the Atlas top bar shows whether the KB is all on its remote ([#1095](https://github.com/BeppeTemp/cartographer/issues/1095)) ([9cb3a8e](https://github.com/BeppeTemp/cartographer/commit/9cb3a8eb19fdbf8c17690a5b47b1b2a232fe8ca7))
* the server version moves from the top bar to the foot of ([64f88d2](https://github.com/BeppeTemp/cartographer/commit/64f88d258455a043b1ae5d48eb09eafa6763893d))
* the sync badge is tinted when it needs attention, and its ([64f88d2](https://github.com/BeppeTemp/cartographer/commit/64f88d258455a043b1ae5d48eb09eafa6763893d))
* the two easter eggs are removed ([64f88d2](https://github.com/BeppeTemp/cartographer/commit/64f88d258455a043b1ae5d48eb09eafa6763893d))
* the Work board drops its text filter and its by-Map ([64f88d2](https://github.com/BeppeTemp/cartographer/commit/64f88d258455a043b1ae5d48eb09eafa6763893d))
* the Work board wraps its columns instead of scrolling ([1788f7d](https://github.com/BeppeTemp/cartographer/commit/1788f7d776d65799541e49ecbc084e1cebb34a83))

#### Bug Fixes

* loading states take the shape of the page they load, with no ([56438ed](https://github.com/BeppeTemp/cartographer/commit/56438ed36a4f34c394d797a640efe0dbb1500869))
* loading, framing and settings layout polished on real KBs ([#1044](https://github.com/BeppeTemp/cartographer/issues/1044)) ([56438ed](https://github.com/BeppeTemp/cartographer/commit/56438ed36a4f34c394d797a640efe0dbb1500869))
* pages use wide screens (1680px) and scroll at the window's ([1788f7d](https://github.com/BeppeTemp/cartographer/commit/1788f7d776d65799541e49ecbc084e1cebb34a83))
* the graph's drift no longer stops on a large KB: it slows to ([56438ed](https://github.com/BeppeTemp/cartographer/commit/56438ed36a4f34c394d797a640efe0dbb1500869))
* the Settings page names the client machine in its header, ([56438ed](https://github.com/BeppeTemp/cartographer/commit/56438ed36a4f34c394d797a640efe0dbb1500869))
* the settings view redacts remote credentials and shows server values to admins only ([#1131](https://github.com/BeppeTemp/cartographer/issues/1131)) ([d96ef33](https://github.com/BeppeTemp/cartographer/commit/d96ef33a33cf938d7ee27380462cb91b21d387fa))
* Work cards with long concept ids no longer overflow under ([1788f7d](https://github.com/BeppeTemp/cartographer/commit/1788f7d776d65799541e49ecbc084e1cebb34a83))


### MCP tools

#### Features

* changes_since returns changes_by_day, every change of the ([1788f7d](https://github.com/BeppeTemp/cartographer/commit/1788f7d776d65799541e49ecbc084e1cebb34a83))
* close three read-tool round trips ([#910](https://github.com/BeppeTemp/cartographer/issues/910)) ([47913a3](https://github.com/BeppeTemp/cartographer/commit/47913a3391db18d2629d5fc2c2e0ede428aa4d73))
* concept_write takes index_entry and the first page of an archive is accepted ([#1105](https://github.com/BeppeTemp/cartographer/issues/1105)) ([d4ff112](https://github.com/BeppeTemp/cartographer/commit/d4ff112a43424a828086662911f5e04cd938055c))
* every connection gets its operating guide in `initialize`, ([608107b](https://github.com/BeppeTemp/cartographer/commit/608107b8d27e7cee76bcf6b715f2e93e71b37b3f))
* initialize carries the operating guide and provisioned clients mark themselves ([#1108](https://github.com/BeppeTemp/cartographer/issues/1108)) ([608107b](https://github.com/BeppeTemp/cartographer/commit/608107b8d27e7cee76bcf6b715f2e93e71b37b3f))
* kb_guide serves the guide and the bundled procedures ([#1113](https://github.com/BeppeTemp/cartographer/issues/1113)) ([ae42a1a](https://github.com/BeppeTemp/cartographer/commit/ae42a1a235fd17eb8e31ee40bbda54a072a76595))
* serve a folder under no workspace binding read-only ([3cd1f74](https://github.com/BeppeTemp/cartographer/commit/3cd1f7466d2af123633b3f75f75bdef831f9c327))
* serve a folder under no workspace binding read-only ([#1046](https://github.com/BeppeTemp/cartographer/issues/1046)) ([3cd1f74](https://github.com/BeppeTemp/cartographer/commit/3cd1f7466d2af123633b3f75f75bdef831f9c327))
* the routed surface and /health follow the caller's token ([#1107](https://github.com/BeppeTemp/cartographer/issues/1107)) ([49a9c6d](https://github.com/BeppeTemp/cartographer/commit/49a9c6d915e8d16694cbb487d12ed7c596a96082))
* write-tool errors name the cause, the hash to retry with and ([ee7e498](https://github.com/BeppeTemp/cartographer/commit/ee7e498c6d428618d3c83937932faa789e50db29)), closes [#838](https://github.com/BeppeTemp/cartographer/issues/838)
* write-tool errors name the cause, the hash to retry with and the way to undo ([#1083](https://github.com/BeppeTemp/cartographer/issues/1083)) ([ee7e498](https://github.com/BeppeTemp/cartographer/commit/ee7e498c6d428618d3c83937932faa789e50db29))

#### Bug Fixes

* /clients lists only the KBs the token can read ([#1035](https://github.com/BeppeTemp/cartographer/issues/1035)) ([c35d18f](https://github.com/BeppeTemp/cartographer/commit/c35d18fe61b22c2c4df7a9423c8c581204f3589c))
* /ready counts and names only the KBs the caller's token reads ([#1111](https://github.com/BeppeTemp/cartographer/issues/1111)) ([574a824](https://github.com/BeppeTemp/cartographer/commit/574a8240d580a01763142f64eba42fdab01ec0f3))
* a non-canonical concept id is refused before authorization ([#1136](https://github.com/BeppeTemp/cartographer/issues/1136)) ([6e6cd78](https://github.com/BeppeTemp/cartographer/commit/6e6cd7890bbcfc52faff22e5744ac8d3cb434099))
* a role narrowed to a map and a type reaches its own collection ([#1104](https://github.com/BeppeTemp/cartographer/issues/1104)) ([2afe5b8](https://github.com/BeppeTemp/cartographer/commit/2afe5b8123a3d70781fe39e75814f38041ef3123))
* a write to a KB without a remote no longer reports a pending push ([#1091](https://github.com/BeppeTemp/cartographer/issues/1091)) ([365ca5b](https://github.com/BeppeTemp/cartographer/commit/365ca5b60a1f968d23adc23e225ce54271c53563))
* concept_move refuses a type the strict target map does not admit ([#938](https://github.com/BeppeTemp/cartographer/issues/938)) ([fb560df](https://github.com/BeppeTemp/cartographer/commit/fb560df201338afbdce37266b3f4a49ee682647b))
* concept_transfer refuses a type the strict target map does not admit ([#952](https://github.com/BeppeTemp/cartographer/issues/952)) ([f5aa238](https://github.com/BeppeTemp/cartographer/commit/f5aa23813440e9e52d3b0ee1a69730f2bbc8a46d))
* every state-changing HTTP request passes the Origin check, takes JSON only and has a size cap ([#1134](https://github.com/BeppeTemp/cartographer/issues/1134)) ([2bd2ac4](https://github.com/BeppeTemp/cartographer/commit/2bd2ac454b4399a9cad92594399f10fdc7dd95c0))
* instructions.md is capped at 64 KiB in the guide and the managed block, and artifact_write refuses a larger one ([#1112](https://github.com/BeppeTemp/cartographer/issues/1112)) ([6baa736](https://github.com/BeppeTemp/cartographer/commit/6baa736c5be8946e5b4d07251503ff2d63b94355))
* operator-directed text reaches only provisioned connections, and no static text points at a dead end ([#1115](https://github.com/BeppeTemp/cartographer/issues/1115)) ([5fceefe](https://github.com/BeppeTemp/cartographer/commit/5fceefe689d0e5de4c16839b4ad439ddf3d12a0c))
* sync_apply runs only for the local operator ([#1135](https://github.com/BeppeTemp/cartographer/issues/1135)) ([373cf68](https://github.com/BeppeTemp/cartographer/commit/373cf682fed70153c57e62acdc900a7cf2af833e))


### Lint & repair

#### Features

* fold a large KB's lint output with a digest mode ([#909](https://github.com/BeppeTemp/cartographer/issues/909)) ([c89828a](https://github.com/BeppeTemp/cartographer/commit/c89828a7ebf82f0f6497066a83790e9da779ff6a))
* template proposals work per map, with the map's own values and an impact preview ([#1089](https://github.com/BeppeTemp/cartographer/issues/1089)) ([add3882](https://github.com/BeppeTemp/cartographer/commit/add38829504b3e03dbf9a69572cd77259210da82))
* unused skills and agents are a Health problem, the Artifacts cards go neutral ([#1053](https://github.com/BeppeTemp/cartographer/issues/1053)) ([18ae41d](https://github.com/BeppeTemp/cartographer/commit/18ae41d4af73113f2189c688f3760d734b4679fd))

#### Bug Fixes

* advanced tools cited by kb-doctor and lint messages come with a core route ([#1076](https://github.com/BeppeTemp/cartographer/issues/1076)) ([358e233](https://github.com/BeppeTemp/cartographer/commit/358e233c00585c4c2a9a3b30468564e3f605964a))
* expand slug ligatures ([#792](https://github.com/BeppeTemp/cartographer/issues/792)) ([#935](https://github.com/BeppeTemp/cartographer/issues/935)) ([5a9949f](https://github.com/BeppeTemp/cartographer/commit/5a9949f57d705649c4395727d9eac3db40ff2041))
* glossary_gap no longer asks for the HTTP methods ([#1061](https://github.com/BeppeTemp/cartographer/issues/1061)) ([246a642](https://github.com/BeppeTemp/cartographer/commit/246a64205934b49b81f4590264e3a6e6c8ce35cc))


### Client & CLI

#### Features

* `cartographer sync --report-to <url>` sends this machine's ([56438ed](https://github.com/BeppeTemp/cartographer/commit/56438ed36a4f34c394d797a640efe0dbb1500869))
* Antigravity emits canonical url key for MCP HTTP (D1030) ([#1031](https://github.com/BeppeTemp/cartographer/issues/1031)) ([2a7dc0b](https://github.com/BeppeTemp/cartographer/commit/2a7dc0b7bb72b8f42ec8ac40aac9c0737a2bf7eb))
* Antigravity receives session-start bootstrap hook (D1007) ([#1029](https://github.com/BeppeTemp/cartographer/issues/1029)) ([83ef012](https://github.com/BeppeTemp/cartographer/commit/83ef012f0e8edff11a6f2ece0f2e8a9907ef2752))
* bind a repository a KB declares in paths.yaml to that KB ([#1052](https://github.com/BeppeTemp/cartographer/issues/1052)) ([b5eabfb](https://github.com/BeppeTemp/cartographer/commit/b5eabfbf68f33b54c596973fad50d375ba0d4d66))
* kb create replaces a forge's boilerplate README, --readme overrides it ([#1094](https://github.com/BeppeTemp/cartographer/issues/1094)) ([d309b63](https://github.com/BeppeTemp/cartographer/commit/d309b632f6d94ddd7230e681e552e0551a59249d))
* kb list --json prints the listing as a JSON document ([#1079](https://github.com/BeppeTemp/cartographer/issues/1079)) ([2099c93](https://github.com/BeppeTemp/cartographer/commit/2099c93466a2447bd427bf272e95f701890079c5))
* resolve names the commands that fix an unresolved key ([#1064](https://github.com/BeppeTemp/cartographer/issues/1064)) ([18f359c](https://github.com/BeppeTemp/cartographer/commit/18f359cfff4e4cbc4e9fd7a7815f44914161e9b3))

#### Bug Fixes

* a bundle artifact is trusted only as the copy embedded in this client ([#1133](https://github.com/BeppeTemp/cartographer/issues/1133)) ([2d262e3](https://github.com/BeppeTemp/cartographer/commit/2d262e32490f9f130a68a1082c386659328e94a3))
* a hook update keeps its registration unless the registrar skips it, and a refused update keeps its lock entry ([#1161](https://github.com/BeppeTemp/cartographer/issues/1161)) ([8425b44](https://github.com/BeppeTemp/cartographer/commit/8425b44e66520bf753f5ef897afc0d1e2086ea11))
* a KB hook or executable file is installed only after approval ([#1141](https://github.com/BeppeTemp/cartographer/issues/1141)) ([c0b1897](https://github.com/BeppeTemp/cartographer/commit/c0b1897017437c8d6cd6aab408df8e1c6fde232a))
* a refused provider directory is skipped with a warning, the others are still set up ([#1159](https://github.com/BeppeTemp/cartographer/issues/1159)) ([40467a6](https://github.com/BeppeTemp/cartographer/commit/40467a6f65875153d00a9bb3a0e1efbe51896daa))
* client bind says that it adds, and shows the resulting binding ([#951](https://github.com/BeppeTemp/cartographer/issues/951)) ([56776d1](https://github.com/BeppeTemp/cartographer/commit/56776d1702058658a2e6a8b2a27f65051c8cddec))
* every client-side config write refuses a symlinked destination ([#1154](https://github.com/BeppeTemp/cartographer/issues/1154)) ([b12db2c](https://github.com/BeppeTemp/cartographer/commit/b12db2c5b22f589a95fc2260731e8412b2dd3f4b))
* every provider root is a prune boundary, .copilot included ([#1142](https://github.com/BeppeTemp/cartographer/issues/1142)) ([b7fe4be](https://github.com/BeppeTemp/cartographer/commit/b7fe4be5376fde6c315bfce0d87378d02f4a8098))
* hooks installed before approvals existed are approved once, unchanged, and approve --pending clears the rest ([#1167](https://github.com/BeppeTemp/cartographer/issues/1167)) ([ae360e0](https://github.com/BeppeTemp/cartographer/commit/ae360e04ef9b6cf6b6a6910db205d49a7bfc399f))
* kb, client and workspace help print the usage to stdout and exit 0 ([#937](https://github.com/BeppeTemp/cartographer/issues/937)) ([76b4af3](https://github.com/BeppeTemp/cartographer/commit/76b4af33fc69f395e40f0b438a0f3ee959fe5aec))
* on macOS a stopped service reports stopped and upgrade-repair leaves it stopped ([#1009](https://github.com/BeppeTemp/cartographer/issues/1009)) ([9a59a9a](https://github.com/BeppeTemp/cartographer/commit/9a59a9a6866160b6de2970d351df1e3b1d269d2e))
* re-render artifacts when a placeholder resolution changes ([#1055](https://github.com/BeppeTemp/cartographer/issues/1055)) ([fa91afb](https://github.com/BeppeTemp/cartographer/commit/fa91afb18b8c5b2dec24684d12c05ad8ccdf7e8f))
* refuse a plain http:// server URL that is not loopback ([#1039](https://github.com/BeppeTemp/cartographer/issues/1039)) ([ca764fc](https://github.com/BeppeTemp/cartographer/commit/ca764fc2c6f01d32ba0349671162c26a5f564ea2))
* say when work moves from open to in-progress ([b0191e0](https://github.com/BeppeTemp/cartographer/commit/b0191e0a6304e8bf70c3f35dd1e651efbf876a1d)), closes [#1073](https://github.com/BeppeTemp/cartographer/issues/1073)
* say when work moves from open to in-progress ([#1080](https://github.com/BeppeTemp/cartographer/issues/1080)) ([b0191e0](https://github.com/BeppeTemp/cartographer/commit/b0191e0a6304e8bf70c3f35dd1e651efbf876a1d))
* status gives each provider its own hook registration hint ([#1015](https://github.com/BeppeTemp/cartographer/issues/1015)) ([74e5fff](https://github.com/BeppeTemp/cartographer/commit/74e5fff6a3867814e5bcef3474cdc3246bbfc7e6))
* status judges a workspace-scoped provider against the bundle and its workspaces ([#1016](https://github.com/BeppeTemp/cartographer/issues/1016)) ([29f8130](https://github.com/BeppeTemp/cartographer/commit/29f8130fa00f040354e3c6ffc28b1d40d119a18a))
* the workspace git exclude works in a linked worktree or submodule ([#1160](https://github.com/BeppeTemp/cartographer/issues/1160)) ([585e35d](https://github.com/BeppeTemp/cartographer/commit/585e35dff11409f4fbc933ca37919f4e8b27fcec))


### Server & KB

#### Features

* a server can override the KB's branch with kbs[].branch, and a clean clone follows the effective branch ([#1098](https://github.com/BeppeTemp/cartographer/issues/1098)) ([c4810cf](https://github.com/BeppeTemp/cartographer/commit/c4810cfc72e7e739869e236ba163237acc291d95))

#### Bug Fixes

* a cancelled git command takes its whole process tree with it on Windows ([#1164](https://github.com/BeppeTemp/cartographer/issues/1164)) ([afe1e4a](https://github.com/BeppeTemp/cartographer/commit/afe1e4a383eafc84b6e9fe5802576dc5b85ced11))
* concept paths refuse symlinks, and lint reports them ([#1040](https://github.com/BeppeTemp/cartographer/issues/1040)) ([49d977a](https://github.com/BeppeTemp/cartographer/commit/49d977a253c3f9466076633b17bbd65bc18d2d1c))
* git push and fetch never block on a credential prompt ([#1010](https://github.com/BeppeTemp/cartographer/issues/1010)) ([84a30ba](https://github.com/BeppeTemp/cartographer/commit/84a30ba4ec1aaba60335bc90a893ef7beb147e5f))
* pin and fix the server git identity at the write gate and FinalizeConflicts ([#1065](https://github.com/BeppeTemp/cartographer/issues/1065)) ([19d44a3](https://github.com/BeppeTemp/cartographer/commit/19d44a3a0486c80dac1d6396ab8b87eb4c34da37))
* refuse option-like and transport-helper remotes in clone, probe and remote add ([#1037](https://github.com/BeppeTemp/cartographer/issues/1037)) ([d1f62f4](https://github.com/BeppeTemp/cartographer/commit/d1f62f4820ee188f92cd251cec0f7d9f2f16d2b6))
* stash with the server identity so a host without git identity can gate writes ([#934](https://github.com/BeppeTemp/cartographer/issues/934)) ([88d3c87](https://github.com/BeppeTemp/cartographer/commit/88d3c87bb3c7b649ba7b2c7caf476e77094663e3))


### General

#### Features

* bundled skills get the cartographer- prefix, old names keep working ([#1059](https://github.com/BeppeTemp/cartographer/issues/1059)) ([e3e19d0](https://github.com/BeppeTemp/cartographer/commit/e3e19d0a756cfaef839efe6b837338921ff84fa0))

#### Bug Fixes

* identity-rejected pushes are diagnosed as such, and unpushed commits can be re-authored with kb reauthor ([#1075](https://github.com/BeppeTemp/cartographer/issues/1075)) ([992b716](https://github.com/BeppeTemp/cartographer/commit/992b716478a0315c4fe6e3e426847cf8b7303951))

## [0.25.1](https://github.com/BeppeTemp/cartographer/compare/v0.25.0...v0.25.1) (2026-10-20)


### Server & KB

#### Bug Fixes

* the writer is the committer and the server file names the ([4d88a51](https://github.com/BeppeTemp/cartographer/commit/4d88a519a0a7f6c3ef71713f69f43e5fd4b14d28))
* the writer is the committer and the server file names the identity per KB ([#953](https://github.com/BeppeTemp/cartographer/issues/953)) ([4d88a51](https://github.com/BeppeTemp/cartographer/commit/4d88a519a0a7f6c3ef71713f69f43e5fd4b14d28))

## [0.25.0](https://github.com/BeppeTemp/cartographer/compare/v0.24.0...v0.25.0) (2026-10-20)


### ⚠ BREAKING CHANGES

* **lint:** the lint has no severity — every finding is a problem ([#949](https://github.com/BeppeTemp/cartographer/issues/949))
* **kb:** the write gate, the safe repairs and the doctor cadence lose their keys ([#945](https://github.com/BeppeTemp/cartographer/issues/945))
* **client:** the client's settings shrink to what a person chooses ([#943](https://github.com/BeppeTemp/cartographer/issues/943))
* init, tools.profile and allowed_origins are fixed, kb_aliases is state, off-loopback needs a token ([#941](https://github.com/BeppeTemp/cartographer/issues/941))
* **kb:** the KB file is the one home of KB settings ([#932](https://github.com/BeppeTemp/cartographer/issues/932))
* **lint:** the lint cannot be escaped ([#931](https://github.com/BeppeTemp/cartographer/issues/931))
* **kb:** one credentials directory for every secret file, the audit log always on and signed ([#930](https://github.com/BeppeTemp/cartographer/issues/930))
* **kb:** the writer is the author of a commit, the server its committer ([#929](https://github.com/BeppeTemp/cartographer/issues/929))
* **kb:** git has one way to write, on any provider ([#917](https://github.com/BeppeTemp/cartographer/issues/917))
* **client:** remove Hermes support and the mechanisms only it used ([#901](https://github.com/BeppeTemp/cartographer/issues/901))

### Atlas

#### Features

* a Retired tab of Activity shows what the KB retired, where it went and why ([#880](https://github.com/BeppeTemp/cartographer/issues/880)) ([b662330](https://github.com/BeppeTemp/cartographer/commit/b662330c7c1c8fd265c0c9733b2711d6a4cc0c0b))
* a Settings row shows a key's purpose and value, and the ([9d9ed6c](https://github.com/BeppeTemp/cartographer/commit/9d9ed6c4bdc0fd3967d72ca73f3f119a6fd330cd))
* every animation on one motion scale, JavaScript included ([#888](https://github.com/BeppeTemp/cartographer/issues/888)) ([daab935](https://github.com/BeppeTemp/cartographer/commit/daab935f5ba9ba910f3c014af7f15512882de8f4))
* Health shows only the lint's problems, grouped by rule ([9d9ed6c](https://github.com/BeppeTemp/cartographer/commit/9d9ed6c4bdc0fd3967d72ca73f3f119a6fd330cd))
* Secrets reads like the Artifacts catalog, and an artifact ([9d9ed6c](https://github.com/BeppeTemp/cartographer/commit/9d9ed6c4bdc0fd3967d72ca73f3f119a6fd330cd))
* Settings opens on the Client tab, with the client's keys as ([9d9ed6c](https://github.com/BeppeTemp/cartographer/commit/9d9ed6c4bdc0fd3967d72ca73f3f119a6fd330cd))
* the Artifacts page lists every kind a KB can hold, even when it has none ([#876](https://github.com/BeppeTemp/cartographer/issues/876)) ([d8f490d](https://github.com/BeppeTemp/cartographer/commit/d8f490da1b58eeece9a209176fc2bd1600bb7566))
* the Atlas finishing pass before 0.25 ([#948](https://github.com/BeppeTemp/cartographer/issues/948)) ([9d9ed6c](https://github.com/BeppeTemp/cartographer/commit/9d9ed6c4bdc0fd3967d72ca73f3f119a6fd330cd))
* the Atlas version opens the release history ([#879](https://github.com/BeppeTemp/cartographer/issues/879)) ([1e64dcf](https://github.com/BeppeTemp/cartographer/commit/1e64dcf77dbff0aa8d6436019a1f80fa4a39bb5d))
* the retired view of a KB, and an Include archived toggle in the palette ([#878](https://github.com/BeppeTemp/cartographer/issues/878)) ([b73150d](https://github.com/BeppeTemp/cartographer/commit/b73150d1385d9f95f5f7a1eb872a3398b0b10dac))
* the UI API serves the release history ([#877](https://github.com/BeppeTemp/cartographer/issues/877)) ([7b9b33e](https://github.com/BeppeTemp/cartographer/commit/7b9b33e2effa22ff88bdd727afa4b20b9e7a49f2))
* Work lists what waits for a person by reason: ([9d9ed6c](https://github.com/BeppeTemp/cartographer/commit/9d9ed6c4bdc0fd3967d72ca73f3f119a6fd330cd))
* contradictions and git conflicts in Health, the journal and ([2e90fb2](https://github.com/BeppeTemp/cartographer/commit/2e90fb2f0d3433cecd8c5a03601c23b80d862e36))
* public static Atlas demo on an astronomy KB ([#750](https://github.com/BeppeTemp/cartographer/issues/750)) ([6acdc60](https://github.com/BeppeTemp/cartographer/commit/6acdc604ffe449af23a3cea964148a94c7b6c964))
* Settings shows the server, the selected Knowledge Base and ([2e90fb2](https://github.com/BeppeTemp/cartographer/commit/2e90fb2f0d3433cecd8c5a03601c23b80d862e36))
* the Atlas surfaces the server's features in six places ([#818](https://github.com/BeppeTemp/cartographer/issues/818)) ([2e90fb2](https://github.com/BeppeTemp/cartographer/commit/2e90fb2f0d3433cecd8c5a03601c23b80d862e36))
* the rail is Atlas, Activity, Work, Health, Artifacts and ([2e90fb2](https://github.com/BeppeTemp/cartographer/commit/2e90fb2f0d3433cecd8c5a03601c23b80d862e36))

#### Bug Fixes

* an untouched graph costs no drawing, and a large one rests its drift ([#889](https://github.com/BeppeTemp/cartographer/issues/889)) ([66fa19e](https://github.com/BeppeTemp/cartographer/commit/66fa19eceb51168bc5f698138cded1dc1d43368b))
* folded groups in Health turn the same chevron as Settings, ([daab935](https://github.com/BeppeTemp/cartographer/commit/daab935f5ba9ba910f3c014af7f15512882de8f4))
* switching KB draws the graph without waiting for the ([d8eed89](https://github.com/BeppeTemp/cartographer/commit/d8eed8988ced1d281fcc875e4f91885bd0444625))
* the 3D graph ticks its simulation at a fixed 60 Hz, so a 120–144 Hz display no longer doubles its CPU ([#736](https://github.com/BeppeTemp/cartographer/issues/736)) ([d8eed89](https://github.com/BeppeTemp/cartographer/commit/d8eed8988ced1d281fcc875e4f91885bd0444625))
* the Export video dialog keeps keyboard focus inside and ([2e90fb2](https://github.com/BeppeTemp/cartographer/commit/2e90fb2f0d3433cecd8c5a03601c23b80d862e36))
* the Atlas formats every date in English, whatever the browser locale ([#805](https://github.com/BeppeTemp/cartographer/issues/805)) ([11a7431](https://github.com/BeppeTemp/cartographer/commit/11a7431941f9e1ba4a52f30a81e1be3e9cddeb60))


### MCP tools

#### Features

* `map_list` returns the whole `_map.md` contract; the Atlas ([2e90fb2](https://github.com/BeppeTemp/cartographer/commit/2e90fb2f0d3433cecd8c5a03601c23b80d862e36))
* artifact_move moves an artifact to another KB ([#822](https://github.com/BeppeTemp/cartographer/issues/822)) ([f9166e1](https://github.com/BeppeTemp/cartographer/commit/f9166e14938b9aa236422d5656fe9454940b59d1))
* concept_transfer moves concepts with their assets to another KB ([#776](https://github.com/BeppeTemp/cartographer/issues/776)) ([c84662e](https://github.com/BeppeTemp/cartographer/commit/c84662ee7de3225794ba3782d175dbfc2e29589b))
* map_delete force removes loose non-concept files ([#770](https://github.com/BeppeTemp/cartographer/issues/770)) ([23e4c61](https://github.com/BeppeTemp/cartographer/commit/23e4c618fdf9c4812bf5d1e0db7819fa01decb0b))
* routed ?kbs= follows a renamed KB ([#819](https://github.com/BeppeTemp/cartographer/issues/819)) ([677d0ac](https://github.com/BeppeTemp/cartographer/commit/677d0ac469f5f657a51e9ec10da44e6daceabced))
* routed ?kbs= serves the mounted subset and reports unknown KBs ([#771](https://github.com/BeppeTemp/cartographer/issues/771)) ([1f57306](https://github.com/BeppeTemp/cartographer/commit/1f57306a75f62544eaa2868f1e56d358563b017d))
* search offers a related block from the link graph ([#823](https://github.com/BeppeTemp/cartographer/issues/823)) ([4b3ee21](https://github.com/BeppeTemp/cartographer/commit/4b3ee216a6a2a99789d57beaa4bc610387ed5480))
* work_list gives each item its reason and counts them ([9d9ed6c](https://github.com/BeppeTemp/cartographer/commit/9d9ed6c4bdc0fd3967d72ca73f3f119a6fd330cd))
* hits carry their size, and a scope that matches nothing says so ([#779](https://github.com/BeppeTemp/cartographer/issues/779)) ([9b1647c](https://github.com/BeppeTemp/cartographer/commit/9b1647c2f852d4444d570f75b06842ad2e5e2033))

#### Bug Fixes

* a client settings report never carries a secret: the client ([9d9ed6c](https://github.com/BeppeTemp/cartographer/commit/9d9ed6c4bdc0fd3967d72ca73f3f119a6fd330cd))
* concept_archive refuses a superseded page ([#886](https://github.com/BeppeTemp/cartographer/issues/886)) ([6d8fac6](https://github.com/BeppeTemp/cartographer/commit/6d8fac6f7c08e817ac4fc748738e8142aead84df))
* concept_move rebases links in an expanded concept's satellites ([#848](https://github.com/BeppeTemp/cartographer/issues/848)) ([b80df23](https://github.com/BeppeTemp/cartographer/commit/b80df237dbb33624a29192c2c12299c5ebd6d1a8))
* concept_new renders the template sample, defaults timestamp ([#849](https://github.com/BeppeTemp/cartographer/issues/849)) ([5657260](https://github.com/BeppeTemp/cartographer/commit/56572605ecc2ecf0bf003629b3faa40d25c5e46d))
* concept_transfer refuses files the target KB's .gitignore excludes ([#891](https://github.com/BeppeTemp/cartographer/issues/891)) ([dc970a1](https://github.com/BeppeTemp/cartographer/commit/dc970a12037fa38d49ee501feffe1391a98087e2))
* concurrent Atlas reads of a cold KB share one lint, and the ([d8eed89](https://github.com/BeppeTemp/cartographer/commit/d8eed8988ced1d281fcc875e4f91885bd0444625))
* reading or searching a KB no longer invalidates its whole-KB ([d8eed89](https://github.com/BeppeTemp/cartographer/commit/d8eed8988ced1d281fcc875e4f91885bd0444625))
* concept_move and concept_transfer authorize every satellite of an expanded concept ([#814](https://github.com/BeppeTemp/cartographer/issues/814)) ([8ef7038](https://github.com/BeppeTemp/cartographer/commit/8ef70386e4f4f6f7d3038aefbf9842b8f48f3c83))
* the Activity page reads the audit log backwards to the page it ([66fa19e](https://github.com/BeppeTemp/cartographer/commit/66fa19eceb51168bc5f698138cded1dc1d43368b))
* the write path applies a map's lint_ignore ([#851](https://github.com/BeppeTemp/cartographer/issues/851)) ([83cacf7](https://github.com/BeppeTemp/cartographer/commit/83cacf7ef2093c43f03a4bf816b027828e8586a2))
* a search hit is no longer recorded as a read ([#778](https://github.com/BeppeTemp/cartographer/issues/778)) ([9a521db](https://github.com/BeppeTemp/cartographer/commit/9a521db6a3d3666c1cc913127392687c7fb61ba6))


### Lint & repair

#### Features

* kb_status inventories what each lint_ignore hides, since when, and reports stale entries ([#872](https://github.com/BeppeTemp/cartographer/issues/872)) ([90f16ea](https://github.com/BeppeTemp/cartographer/commit/90f16eacb00ea780e59d2a04aa1bbd0fe924b305))
* the lint cannot be escaped ([#931](https://github.com/BeppeTemp/cartographer/issues/931)) ([e45d037](https://github.com/BeppeTemp/cartographer/commit/e45d0370cdd8813a96057fcf269a00704e14aa33))
* the lint has no severity — every finding is a problem ([#949](https://github.com/BeppeTemp/cartographer/issues/949)) ([1df1b93](https://github.com/BeppeTemp/cartographer/commit/1df1b93d3dd07c603a606e0e248e526110fcabe4))

#### Bug Fixes

* a duplicate_candidate pair linked both ways is closed ([#893](https://github.com/BeppeTemp/cartographer/issues/893)) ([a4a76ef](https://github.com/BeppeTemp/cartographer/commit/a4a76ef8563456c3d65ca83ecbe1768988ec79b4))
* a map's lint_ignore cannot silence a never-suppressed check ([#874](https://github.com/BeppeTemp/cartographer/issues/874)) ([ada9718](https://github.com/BeppeTemp/cartographer/commit/ada971815721f266a0cc0d522bf8424557591877))
* a map's lint_ignore dismisses kb_review kinds ([#847](https://github.com/BeppeTemp/cartographer/issues/847)) ([6585d89](https://github.com/BeppeTemp/cartographer/commit/6585d896f70d8699e07d3c3928bdc2b27cab6475))
* a retired concept in a live map gets no index or orphan finding ([#852](https://github.com/BeppeTemp/cartographer/issues/852)) ([938cb6e](https://github.com/BeppeTemp/cartographer/commit/938cb6ec3a31aa98ed8f36716e74c0634dbb4290))
* duplicate_link repair keeps a links heading the template requires ([#850](https://github.com/BeppeTemp/cartographer/issues/850)) ([4934ab2](https://github.com/BeppeTemp/cartographer/commit/4934ab26c536649f85c3b13713f11a12690927d0))
* stale_claim waits until the day after review_after ([#846](https://github.com/BeppeTemp/cartographer/issues/846)) ([bbee406](https://github.com/BeppeTemp/cartographer/commit/bbee4065a373a9e167c0f8f36ba05193bb1cb31b))
* the whole-KB lint runs its per-concept checks on every core, ([d8eed89](https://github.com/BeppeTemp/cartographer/commit/d8eed8988ced1d281fcc875e4f91885bd0444625))
* unknown_type checks a strict map against its own concept_types ([#897](https://github.com/BeppeTemp/cartographer/issues/897)) ([78db7ec](https://github.com/BeppeTemp/cartographer/commit/78db7ec2547f3704d49e93a860a91a1951df6453))
* unknown_type knows the types the server keys on ([#892](https://github.com/BeppeTemp/cartographer/issues/892)) ([1dffa6b](https://github.com/BeppeTemp/cartographer/commit/1dffa6b05d23b43f5bf07670270850794e063582))


### Client & CLI

#### Features

* `cartographer sync` reports the client's own settings, ([2e90fb2](https://github.com/BeppeTemp/cartographer/commit/2e90fb2f0d3433cecd8c5a03601c23b80d862e36))
* remove Hermes support and the mechanisms only it used ([#901](https://github.com/BeppeTemp/cartographer/issues/901)) ([482ac83](https://github.com/BeppeTemp/cartographer/commit/482ac839d5f0b266868bf2cd9e0e49615a3c8dbd))
* scope a session's KBs to its folder through a local stdio bridge ([#895](https://github.com/BeppeTemp/cartographer/issues/895)) ([95ebdd8](https://github.com/BeppeTemp/cartographer/commit/95ebdd8439f61947a29ee004e654086d5d01c020))
* settings files list the keys left unset under an ([9d9ed6c](https://github.com/BeppeTemp/cartographer/commit/9d9ed6c4bdc0fd3967d72ca73f3f119a6fd330cd))
* sync writes the Claude MCP entry to every declared config dir ([#773](https://github.com/BeppeTemp/cartographer/issues/773)) ([60bd7af](https://github.com/BeppeTemp/cartographer/commit/60bd7af1172549d237c486a12fbb5ef99ea1a562))
* the client's settings shrink to what a person chooses ([#943](https://github.com/BeppeTemp/cartographer/issues/943)) ([f97a5b7](https://github.com/BeppeTemp/cartographer/commit/f97a5b721656dfe90c85f59781997090e475c4d2))
* kb unmount retires a KB from the local service ([#777](https://github.com/BeppeTemp/cartographer/issues/777)) ([59928f8](https://github.com/BeppeTemp/cartographer/commit/59928f84d89e72796d3d4cf52533b604eb3d8f4b))
* the generated instructions say when to use graph_context ([#780](https://github.com/BeppeTemp/cartographer/issues/780)) ([70988d2](https://github.com/BeppeTemp/cartographer/commit/70988d28f0b991f7052593ee09cc0e5da549cdaf))
* kb-doctor 3.1 - tiered delegation, token economy, read-only audit scripts ([#844](https://github.com/BeppeTemp/cartographer/issues/844)) ([39f948d](https://github.com/BeppeTemp/cartographer/commit/39f948d2a3d0516544c077e8d735253f320b87d1))

#### Bug Fixes

* name the lint_ignore form that is honored in the write-findings hint ([#763](https://github.com/BeppeTemp/cartographer/issues/763)) ([6639b1b](https://github.com/BeppeTemp/cartographer/commit/6639b1bfc8f8e46ec258a7c939063ffbddf445f5))


### Server & KB

#### Features

* one settings view with origin, as cartographer config and an Atlas page ([#769](https://github.com/BeppeTemp/cartographer/issues/769)) ([81643ba](https://github.com/BeppeTemp/cartographer/commit/81643ba27e9f6dce741adbd22b5cd2ae7eb77358))
* settings schema and self-documenting config files ([#767](https://github.com/BeppeTemp/cartographer/issues/767)) ([5210b98](https://github.com/BeppeTemp/cartographer/commit/5210b98870a40dfe35ca759073c0b05e4f4b0af9))
* git has one way to write, on any provider ([#917](https://github.com/BeppeTemp/cartographer/issues/917)) ([884c047](https://github.com/BeppeTemp/cartographer/commit/884c047a953c152a5d3641609a8d2e209c502670))
* KB-carried policy settings in settings.yaml ([#774](https://github.com/BeppeTemp/cartographer/issues/774)) ([0c5f9b0](https://github.com/BeppeTemp/cartographer/commit/0c5f9b012b40e484cbe23dc49c2381f8bdf2b6b4))
* one credentials directory for every secret file, the audit log always on and signed ([#930](https://github.com/BeppeTemp/cartographer/issues/930)) ([d3cc097](https://github.com/BeppeTemp/cartographer/commit/d3cc09756da7302880cf2c1048c098bd79238a96))
* the KB file is the one home of KB settings ([#932](https://github.com/BeppeTemp/cartographer/issues/932)) ([67b4d36](https://github.com/BeppeTemp/cartographer/commit/67b4d36aec785a4e1c6dee8e85e68f62fd41559a))
* the write gate, the safe repairs and the doctor cadence lose their keys ([#945](https://github.com/BeppeTemp/cartographer/issues/945)) ([6ed395c](https://github.com/BeppeTemp/cartographer/commit/6ed395c18edf5cf26dc7d598aa1d48485eaee824))
* the writer is the author of a commit, the server its committer ([#929](https://github.com/BeppeTemp/cartographer/issues/929)) ([bb06e7d](https://github.com/BeppeTemp/cartographer/commit/bb06e7d716d552acf823fbf1d801baefa3d283aa))

#### Bug Fixes

* run git in the C locale, so outcomes are recognised under a translated git ([#811](https://github.com/BeppeTemp/cartographer/issues/811)) ([66a7b8e](https://github.com/BeppeTemp/cartographer/commit/66a7b8e268e0d316ec94ae4f501db222598b4ac5))
* --commit no longer waits 30s on the KB lock it already holds ([#810](https://github.com/BeppeTemp/cartographer/issues/810)) ([aa42b1a](https://github.com/BeppeTemp/cartographer/commit/aa42b1a1d078d873d33deba0f4d5bd33e3476a59))
* a KB without a skills/ folder has no skills, not an error ([9d9ed6c](https://github.com/BeppeTemp/cartographer/commit/9d9ed6c4bdc0fd3967d72ca73f3f119a6fd330cd))
* concept_expand leaves dangling asset links as written ([#766](https://github.com/BeppeTemp/cartographer/issues/766)) ([44007de](https://github.com/BeppeTemp/cartographer/commit/44007de2a45246febab325f5c90de863cb9703fc))
* kb rename rewrites this machine's client bindings ([#765](https://github.com/BeppeTemp/cartographer/issues/765)) ([69f7c55](https://github.com/BeppeTemp/cartographer/commit/69f7c55cf4d01414b853501cf27fcaa3644058bb))
* keep agent tool state out of the external-changes commit ([#764](https://github.com/BeppeTemp/cartographer/issues/764)) ([4a3362b](https://github.com/BeppeTemp/cartographer/commit/4a3362b32e9d4f744578a2ee3ed956460cb95b8e))
* the KB's policy is one immutable snapshot, so a settings refresh never races a read ([#816](https://github.com/BeppeTemp/cartographer/issues/816)) ([828e481](https://github.com/BeppeTemp/cartographer/commit/828e48171e83a2ca914256de91b5e2239b06176f))


### General

#### Features

* init, tools.profile and allowed_origins are fixed, kb_aliases is state, off-loopback needs a token ([#941](https://github.com/BeppeTemp/cartographer/issues/941)) ([ad86b0b](https://github.com/BeppeTemp/cartographer/commit/ad86b0bd0366fbdc3f4a3d8a3bd7c343165e9b61))

#### Bug Fixes

* **okf:** decode doubled apostrophes in single-quoted frontmatter ([#866](https://github.com/BeppeTemp/cartographer/issues/866)) ([3a8acd7](https://github.com/BeppeTemp/cartographer/commit/3a8acd74fa3673349c77b9765e6031fb77cc4f06))

## [0.24.0](https://github.com/BeppeTemp/cartographer/compare/v0.23.0...v0.24.0) (2026-10-12)


### Features

* a write whose push failed (not a conflict) reports committed, ([fc6e1c2](https://github.com/BeppeTemp/cartographer/commit/fc6e1c2839cedc2deeb5762331fe01fa0b4bad1b))
* Cartographer never starts a kb-doctor session by itself ([#704](https://github.com/BeppeTemp/cartographer/issues/704)) ([5f6e7cb](https://github.com/BeppeTemp/cartographer/commit/5f6e7cbc7fbf7a9ea23ecba2fc2acb9baf851e1f))
* Cartographer never starts a kb-doctor session by itself. The scheduled headless doctor (`doctor schedule|unschedule|status|run`, D369, installed by default since D690) is removed together with its server declaration route (`/api/doctor-schedule`) and its client opt-out field. `connect`, `sync` (the path a Homebrew upgrade reaches) and `upgrade-repair` remove the job 0.22/0.23 installed, printing one line when there was one; `doctor run|schedule|…` now fail as unknown arguments instead of running every check. The nudge always asks the agent to propose a session and wait for the operator (the old `assisted` mode); `doctor_mode` is still validated but ignored, and `kb_status` reports it as `assisted` so a skill synced before 0.24 does not fall back to unattended; the default budget is 10 and the default interval 14 days. The kb-doctor skill (3.0) follows: a session starts only on the operator's request, runs assisted or, when handed over, delegated, and asks a missing fact in the session, recording a gap only when nobody can answer it yet. ([5f6e7cb](https://github.com/BeppeTemp/cartographer/commit/5f6e7cbc7fbf7a9ea23ecba2fc2acb9baf851e1f))
* **cli:** kb create --remote adopts a forge's initial commit ([#732](https://github.com/BeppeTemp/cartographer/issues/732)) ([c80b8b3](https://github.com/BeppeTemp/cartographer/commit/c80b8b3f18c418220c0b9313611adccdd38b3ca6))
* **cli:** kb create/clone --artifact-write mounts the KB with artifact writes on ([#729](https://github.com/BeppeTemp/cartographer/issues/729)) ([11bde3c](https://github.com/BeppeTemp/cartographer/commit/11bde3c18476270f1f11c726761c78d3ae4354e9))
* **dev:** live sessions with make dev, the live-dev skill and the live-implementer subagent ([#703](https://github.com/BeppeTemp/cartographer/issues/703)) ([cf211d0](https://github.com/BeppeTemp/cartographer/commit/cf211d0822a8ae3b4a1aedfcc95ccd9e66653e9b))
* **kb_status:** report behind count, last successful push and last sync-in ([#726](https://github.com/BeppeTemp/cartographer/issues/726)) ([f55b0f7](https://github.com/BeppeTemp/cartographer/commit/f55b0f7cd4706e1692faac98fe6821e87beebc4c))
* **lint:** report map_oversize on the write that pushes a map past its threshold ([#733](https://github.com/BeppeTemp/cartographer/issues/733)) ([95a0ca9](https://github.com/BeppeTemp/cartographer/commit/95a0ca94b53ec6c4a629988f32ff6d0a65ed5cbb))
* map_create and map_update return warnings for a title kb_review ([fc6e1c2](https://github.com/BeppeTemp/cartographer/commit/fc6e1c2839cedc2deeb5762331fe01fa0b4bad1b))
* **mcp:** concept_batch and concept_new can add a curated index entry on creation ([#731](https://github.com/BeppeTemp/cartographer/issues/731)) ([0f7f1ab](https://github.com/BeppeTemp/cartographer/commit/0f7f1ab9c472444c1d75551da447d31828c3bad0))
* **mcp:** concept_new accepts list values for template variables ([#727](https://github.com/BeppeTemp/cartographer/issues/727)) ([98c4a94](https://github.com/BeppeTemp/cartographer/commit/98c4a94b644e1111763ed87bc176cae2020d2eda))
* **mcp:** record the calling agent client as an Agent commit trailer ([#735](https://github.com/BeppeTemp/cartographer/issues/735)) ([b32ecf9](https://github.com/BeppeTemp/cartographer/commit/b32ecf978be58db97486fdebfbff4816a95e51bb))
* **mcp:** tell open agent sessions when a KB they cannot see is mounted ([#734](https://github.com/BeppeTemp/cartographer/issues/734)) ([27dab01](https://github.com/BeppeTemp/cartographer/commit/27dab0190e819a1a0f65abf552d9922f5af723f6))
* **sync:** workspace bind writes a Cartographer MCP entry restricted to the workspace's KBs ([#728](https://github.com/BeppeTemp/cartographer/issues/728)) ([a8b734e](https://github.com/BeppeTemp/cartographer/commit/a8b734e0e69bb3608940b86f5e71e7aeec9d6a1c))
* the background repair runs at every server start, after a pull that moved HEAD and on its interval, instead of waiting for an interval after the last logged run: an upgrade that adds a check no longer leaves its fixes queued for a day. ([5f6e7cb](https://github.com/BeppeTemp/cartographer/commit/5f6e7cbc7fbf7a9ea23ecba2fc2acb9baf851e1f))
* **webui:** `liquid glass` in the search palette turns the Atlas to ([c06fa99](https://github.com/BeppeTemp/cartographer/commit/c06fa9979a4e1c379a5024ca5aa466042ad71968))
* **webui:** `tako mode` in the search palette dresses the Atlas as a ([c06fa99](https://github.com/BeppeTemp/cartographer/commit/c06fa9979a4e1c379a5024ca5aa466042ad71968))
* **webui:** a Secrets panel lists the KB's `secrets/*.sops.yaml` files ([1eaf66f](https://github.com/BeppeTemp/cartographer/commit/1eaf66f9df5c228b4961b444d5c9decbae4fec2d))
* **webui:** error states are designed cards with a retry, Activity and ([1eaf66f](https://github.com/BeppeTemp/cartographer/commit/1eaf66f9df5c228b4961b444d5c9decbae4fec2d))
* **webui:** first load shows the shell's skeleton instead of grey bars; ([1eaf66f](https://github.com/BeppeTemp/cartographer/commit/1eaf66f9df5c228b4961b444d5c9decbae4fec2d))
* **webui:** Secrets panel with in-browser sops decryption, and Atlas polish ([#708](https://github.com/BeppeTemp/cartographer/issues/708)) ([1eaf66f](https://github.com/BeppeTemp/cartographer/commit/1eaf66f9df5c228b4961b444d5c9decbae4fec2d))
* **webui:** the Atlas Health panel shows what Cartographer found and, on a second tab, what it checks. *Issues*: the kinds of issue found and every occurrence; a page field (one square per page, clustered by Map, amber for a problem, blue for a suggestion, split on the diagonal for both; hovering a row lights its pages in that row's colour; a Map's name filters the page); then *Problems* and *Suggestions*, one row per kind with a weight bar, opened to *What it is*, *To fix* and one line per case whose pages unfold on click. The suggestions include the `kb_review` proposals, read through a new read-only `GET /api/ui/v1/kbs/{kb}/maintenance/review`. *What it checks*: how checking works in three steps, the result on this KB, the trend, and every rule by folded category with what it looks for. The rail marks Health with a dot instead of a findings count. ([5f6e7cb](https://github.com/BeppeTemp/cartographer/commit/5f6e7cbc7fbf7a9ea23ecba2fc2acb9baf851e1f))
* **webui:** the brand in the top bar returns to the Atlas on *All*, ([1eaf66f](https://github.com/BeppeTemp/cartographer/commit/1eaf66f9df5c228b4961b444d5c9decbae4fec2d))
* **webui:** the graph keeps its picture across moves — coming back to ([1eaf66f](https://github.com/BeppeTemp/cartographer/commit/1eaf66f9df5c228b4961b444d5c9decbae4fec2d))
* **webui:** two easter eggs in the search palette ([#709](https://github.com/BeppeTemp/cartographer/issues/709)) ([c06fa99](https://github.com/BeppeTemp/cartographer/commit/c06fa9979a4e1c379a5024ca5aa466042ad71968))
* write responses warn early about titles, push state and doctor debt ([#721](https://github.com/BeppeTemp/cartographer/issues/721)) ([fc6e1c2](https://github.com/BeppeTemp/cartographer/commit/fc6e1c2839cedc2deeb5762331fe01fa0b4bad1b))


### Bug Fixes

* cartographer client bind asks the server for the mounted KBs before ([fc6e1c2](https://github.com/BeppeTemp/cartographer/commit/fc6e1c2839cedc2deeb5762331fe01fa0b4bad1b))
* doctor_suggested ignores info findings until the first doctor ([fc6e1c2](https://github.com/BeppeTemp/cartographer/commit/fc6e1c2839cedc2deeb5762331fe01fa0b4bad1b))
* index links, Sources and value-contract proposals behave on large imported KBs ([#720](https://github.com/BeppeTemp/cartographer/issues/720)) ([cb79e46](https://github.com/BeppeTemp/cartographer/commit/cb79e4654aa76c250be0dd6eb4348dcc967e6dbe))
* **lint:** unknown_type is info outside maps that adopted types ([#722](https://github.com/BeppeTemp/cartographer/issues/722)) ([75ec4df](https://github.com/BeppeTemp/cartographer/commit/75ec4df64904fafb0153ab16229f205154a40ce2))
* **sync:** write the newest OpenCode plugin shape when the version cannot be read ([#730](https://github.com/BeppeTemp/cartographer/issues/730)) ([1770f54](https://github.com/BeppeTemp/cartographer/commit/1770f5428a748c8b30e0af0aad0f87d4eb54826d))
* **webui:** a full-text search with no hit (`results: null`) no longer ([1eaf66f](https://github.com/BeppeTemp/cartographer/commit/1eaf66f9df5c228b4961b444d5c9decbae4fec2d))
* **webui:** the camera no longer stops and sets off again at the end of ([1eaf66f](https://github.com/BeppeTemp/cartographer/commit/1eaf66f9df5c228b4961b444d5c9decbae4fec2d))
* **webui:** the video export ends with an error instead of waiting ([1eaf66f](https://github.com/BeppeTemp/cartographer/commit/1eaf66f9df5c228b4961b444d5c9decbae4fec2d))

## [0.23.0](https://github.com/BeppeTemp/cartographer/compare/v0.22.2...v0.23.0) (2026-10-10)


### Features

* **cli:** connect schedules the headless doctor by default (D690) ([#693](https://github.com/BeppeTemp/cartographer/issues/693)) ([f373058](https://github.com/BeppeTemp/cartographer/commit/f373058356143c419f0cb171baf490809ab402cd))
* **webui:** growth video rendered offline at 60 fps, in the background (D691) ([#694](https://github.com/BeppeTemp/cartographer/issues/694)) ([071b27e](https://github.com/BeppeTemp/cartographer/commit/071b27eccaee7a6c55a4526894053fc62a465e0f))


### Bug Fixes

* **cli:** unattended sync and scheduled doctor read the client token from a private file (D699) ([#701](https://github.com/BeppeTemp/cartographer/issues/701)) ([3c7a400](https://github.com/BeppeTemp/cartographer/commit/3c7a400f26eaa3a7a29793e3ca344fd07c4f46a3))
* **webui:** the rail's Maps open the Atlas; Health filters by Map in the page ([#698](https://github.com/BeppeTemp/cartographer/issues/698)) ([79b7600](https://github.com/BeppeTemp/cartographer/commit/79b7600b7ded952d60035a514d93c537f757ae4a))

## [0.22.2](https://github.com/BeppeTemp/cartographer/compare/v0.22.1...v0.22.2) (2026-10-10)


### Bug Fixes

* **mcpserver:** changes_since no longer loops when a page moves away and back ([#696](https://github.com/BeppeTemp/cartographer/issues/696)) ([0796406](https://github.com/BeppeTemp/cartographer/commit/0796406c100a3408cd8b090e02a358e95b794a1a))
* **mcpserver:** list_items_dropped no longer fires when a scalar replaces a scalar ([#689](https://github.com/BeppeTemp/cartographer/issues/689)) ([4bc9c61](https://github.com/BeppeTemp/cartographer/commit/4bc9c6184b5d14f2934e6721a902a17c62257d20))
* **service:** a sandboxed HOME never registers with the account's per-user scheduler ([#684](https://github.com/BeppeTemp/cartographer/issues/684)) ([2196c88](https://github.com/BeppeTemp/cartographer/commit/2196c8880ebbef75a8465cea87612ea1f1b08337))

## [0.22.1](https://github.com/BeppeTemp/cartographer/compare/v0.22.0...v0.22.1) (2026-10-10)


### Bug Fixes

* **config:** read ${NAME} secrets in auth.tokens and audit.key_seed from the environment ([#681](https://github.com/BeppeTemp/cartographer/issues/681)) ([7c843fc](https://github.com/BeppeTemp/cartographer/commit/7c843fc0378127adb893ab5128471c2c5f333806))

## [0.22.0](https://github.com/BeppeTemp/cartographer/compare/v0.21.0...v0.22.0) (2026-10-10)


### Features

* **auth:** a token may name the git author of its writes ([#594](https://github.com/BeppeTemp/cartographer/issues/594)) ([445454d](https://github.com/BeppeTemp/cartographer/commit/445454dc429426ac40b3e628a4b4025957bb858b))
* **cli:** scheduled headless doctor sessions (D369) ([#665](https://github.com/BeppeTemp/cartographer/issues/665)) ([26b738c](https://github.com/BeppeTemp/cartographer/commit/26b738c89325a0046246bf43c6caaefec311b843)), closes [#660](https://github.com/BeppeTemp/cartographer/issues/660)
* **configurator:** GitHub Copilot CLI as a supported provider (D676) ([#679](https://github.com/BeppeTemp/cartographer/issues/679)) ([1b6b7a5](https://github.com/BeppeTemp/cartographer/commit/1b6b7a5e4788c54c5d7926ea51fe79c740de2760))
* **health:** history of lint totals and trend (D370) ([#667](https://github.com/BeppeTemp/cartographer/issues/667)) ([11c0999](https://github.com/BeppeTemp/cartographer/commit/11c0999cb66b5e6a5a9c0d4c9f09ea377f0d22de))
* **kb:** every page follows a template its map allows (D352) ([#635](https://github.com/BeppeTemp/cartographer/issues/635)) ([6abd2a9](https://github.com/BeppeTemp/cartographer/commit/6abd2a95532416ceebf83691359a2ce30e4913e1))
* **lint:** drift audit closes blind spots; writes commit only their own changes (D357) ([#634](https://github.com/BeppeTemp/cartographer/issues/634)) ([bfdd531](https://github.com/BeppeTemp/cartographer/commit/bfdd5310a0ffd475072fcce0bf8b538ae133c952))
* **lint:** every check active by default, inactive ones say why (D371) ([#668](https://github.com/BeppeTemp/cartographer/issues/668)) ([e777181](https://github.com/BeppeTemp/cartographer/commit/e777181e7045b5726ab5ad10115840cead7946ea))
* **lint:** invalid pages are lint checks and repairable (D356) ([#633](https://github.com/BeppeTemp/cartographer/issues/633)) ([243cde5](https://github.com/BeppeTemp/cartographer/commit/243cde570ff73d4147c71e62d98f3d9b5482a40a))
* **lint:** journal open state from a contract open_field, harvest_after 0 is off (D347) ([#627](https://github.com/BeppeTemp/cartographer/issues/627)) ([8df8465](https://github.com/BeppeTemp/cartographer/commit/8df8465d5f797969080106bc5fe3483700e2be8a))
* **lint:** mechanical fixes for index_lists_retired, link_to_retired and decorative titles (D366) ([#666](https://github.com/BeppeTemp/cartographer/issues/666)) ([bcd9e52](https://github.com/BeppeTemp/cartographer/commit/bcd9e52ed5cd9ee9da71501b45383ca81a57c398))
* **lint:** work maps default stale_after to 30 days, 0 is off (D346) ([#624](https://github.com/BeppeTemp/cartographer/issues/624)) ([c076b92](https://github.com/BeppeTemp/cartographer/commit/c076b9208d4451c4262e41ac88bc50b77f5ece47))
* **mcpserver:** append/remove list items on patch, read grep, patch hints (D342) ([#621](https://github.com/BeppeTemp/cartographer/issues/621)) ([405e548](https://github.com/BeppeTemp/cartographer/commit/405e54809ea95892df79376a93f6e23139a5d532))
* **mcpserver:** concept_archive retires a page in one commit; lint index_lists_retired (D344) ([#631](https://github.com/BeppeTemp/cartographer/issues/631)) ([1eb59d9](https://github.com/BeppeTemp/cartographer/commit/1eb59d99e08201c05dd1b75efce18efa4a33069f))
* **mcpserver:** opt-in write gate refusing writes that introduce findings (D350) ([#626](https://github.com/BeppeTemp/cartographer/issues/626)) ([49e5b0c](https://github.com/BeppeTemp/cartographer/commit/49e5b0cc6057d7ce9f01bc000e1c4db2697871da))
* **mcpserver:** reasoned denials, field vocabularies in map_list, concept_list fields, search OR floor (D343) ([#629](https://github.com/BeppeTemp/cartographer/issues/629)) ([d138783](https://github.com/BeppeTemp/cartographer/commit/d1387834e66829f9918312b69dd47103b5d63703))
* **mcpserver:** repair on write for auto_repair checks (D349) ([#625](https://github.com/BeppeTemp/cartographer/issues/625)) ([8bcbd86](https://github.com/BeppeTemp/cartographer/commit/8bcbd86abf4d98a47581c05996a5d1d7661e35cf))
* **mcpserver:** repairs run to a per-concept fixpoint, in stages (D355) ([#632](https://github.com/BeppeTemp/cartographer/issues/632)) ([e13e573](https://github.com/BeppeTemp/cartographer/commit/e13e5738bd145cff3e48c584bc9ee5942610ebc8))
* **mcpserver:** the kb-doctor session runs unattended by default (D358) ([#641](https://github.com/BeppeTemp/cartographer/issues/641)) ([7f07187](https://github.com/BeppeTemp/cartographer/commit/7f071873acf3f608a486cba7a9c2cb5fc979381a))
* **mcpserver:** write response reports repeated facts (D351) ([#628](https://github.com/BeppeTemp/cartographer/issues/628)) ([c49d5db](https://github.com/BeppeTemp/cartographer/commit/c49d5db90dec9078781d5ad0d63b88f117bad6c4))
* **peers:** agent sessions on one server message each other (beta, D341) ([#584](https://github.com/BeppeTemp/cartographer/issues/584)) ([7e2d764](https://github.com/BeppeTemp/cartographer/commit/7e2d76465288c31935f521131f2d1c9a2d9b869f))
* **provisioning:** Codex write-findings hook through additionalContext (D361) ([#651](https://github.com/BeppeTemp/cartographer/issues/651)) ([443c68a](https://github.com/BeppeTemp/cartographer/commit/443c68a20cb2289757eb07ac9c8fa231d57dfa5e))
* **provisioning:** Crush hooks and project configuration (D363) ([#653](https://github.com/BeppeTemp/cartographer/issues/653)) ([d02e75f](https://github.com/BeppeTemp/cartographer/commit/d02e75fb79ebd377393b2b1e1979219b8c2628d4))
* **provisioning:** OpenCode 2.x write-findings hook through a dedicated plugin (D362) ([#652](https://github.com/BeppeTemp/cartographer/issues/652)) ([d7eb0b3](https://github.com/BeppeTemp/cartographer/commit/d7eb0b30d66cde4c2246633b3d0585bf1727f0a1))
* **provisioning:** project-local cells for Antigravity and Hermes (D364) ([#655](https://github.com/BeppeTemp/cartographer/issues/655)) ([77a66ad](https://github.com/BeppeTemp/cartographer/commit/77a66addc68f68d7feeb43ed293b44dfabe2b7a8))
* **provisioning:** write findings reach the agent through a client-generated hook (D353) ([#636](https://github.com/BeppeTemp/cartographer/issues/636)) ([5f0e0bb](https://github.com/BeppeTemp/cartographer/commit/5f0e0bb5f993888a71bf782ecb3356ae20272385))
* **serve:** listen before the KBs are cloned and indexed (D348) ([#620](https://github.com/BeppeTemp/cartographer/issues/620)) ([c079b22](https://github.com/BeppeTemp/cartographer/commit/c079b22b40b74161cf29e74a62e80efcda865d6a))
* **webui:** export the growth replay as a shareable video (D677) ([#678](https://github.com/BeppeTemp/cartographer/issues/678)) ([ec9085b](https://github.com/BeppeTemp/cartographer/commit/ec9085b6c27bd54479f2c96d8e4aa53a6e18693a))
* **webui:** live graph growth, growth replay, Activity and Health rework ([#664](https://github.com/BeppeTemp/cartographer/issues/664)) ([4c3f61c](https://github.com/BeppeTemp/cartographer/commit/4c3f61cfbc7b03c68cb5c3a4930e0f0be22a62f5))


### Bug Fixes

* **ci:** build the listen-first test off Windows only, vet for Windows in the gate ([#670](https://github.com/BeppeTemp/cartographer/issues/670)) ([8d723fb](https://github.com/BeppeTemp/cartographer/commit/8d723fbed73838de4c35b5e8fa93f099407e7dd2))
* **ci:** Windows-portable expectations in two tests, 20m go test timeout ([#671](https://github.com/BeppeTemp/cartographer/issues/671)) ([821e42a](https://github.com/BeppeTemp/cartographer/commit/821e42acac45d79f73e3ac4f77a1375da4b73e4e))
* **hero:** crop the screencast to the page from its metadata ([#642](https://github.com/BeppeTemp/cartographer/issues/642)) ([d506849](https://github.com/BeppeTemp/cartographer/commit/d5068491d0532c7bdde6e69ee1e13252d85bd4ef))
* **provisioning:** generate OpenCode 2.x plugin shape ([#643](https://github.com/BeppeTemp/cartographer/issues/643)) ([0b83ed6](https://github.com/BeppeTemp/cartographer/commit/0b83ed6af1880e6cd53536ebfc15ab244b57fcab))
* **provisioning:** move pre-D363 workspace MCP entries and keep every provider's exclusions ([#657](https://github.com/BeppeTemp/cartographer/issues/657)) ([6ce340e](https://github.com/BeppeTemp/cartographer/commit/6ce340e41a193a1a2920f8e06f2b6d882d29ac59))
* **provisioning:** OpenCode skills and agents move to its config directory (D360) ([#650](https://github.com/BeppeTemp/cartographer/issues/650)) ([d00b61d](https://github.com/BeppeTemp/cartographer/commit/d00b61d3aa6399f3d53244e5f4bc43d2b227f43f))
* **review:** kb_review ignores series pages and historical links (D345) ([#622](https://github.com/BeppeTemp/cartographer/issues/622)) ([1a964c0](https://github.com/BeppeTemp/cartographer/commit/1a964c013e4b5e2ee26268b795c8fce67ee4d7e2))
* **webui:** Health's jump to a check survives an engine without scrollIntoView ([#669](https://github.com/BeppeTemp/cartographer/issues/669)) ([00613df](https://github.com/BeppeTemp/cartographer/commit/00613df72ee3fde4105563b3b832425fc4bb40d8))
* **webui:** keep the Health state word inside its ring ([#587](https://github.com/BeppeTemp/cartographer/issues/587)) ([df0d001](https://github.com/BeppeTemp/cartographer/commit/df0d0010ffa2bde3f87f5f6a6e5ab73372cfea2a))


### Reverts

* agent-to-agent messaging (D341) ([#586](https://github.com/BeppeTemp/cartographer/issues/586)) ([0ed639f](https://github.com/BeppeTemp/cartographer/commit/0ed639f08cfcd4d4292982879c9f7b630117c3b2))

## [0.21.0](https://github.com/BeppeTemp/cartographer/compare/v0.20.0...v0.21.0) (2026-10-07)


### Features

* **atlas:** live refresh, Health panel and a redesign of the reading panels ([#582](https://github.com/BeppeTemp/cartographer/issues/582)) ([eade711](https://github.com/BeppeTemp/cartographer/commit/eade711884b42ff9bdabcff261287ab53c553cf1))
* **lint:** call the doctor until the Observatory is empty (D336) ([#579](https://github.com/BeppeTemp/cartographer/issues/579)) ([06df205](https://github.com/BeppeTemp/cartographer/commit/06df2057b8ac1cf32fd5b8ffb020bcd5b035d0db))

## [0.20.0](https://github.com/BeppeTemp/cartographer/compare/v0.19.2...v0.20.0) (2026-10-07)


### Features

* **git:** kbs[].git_branch picks the branch a local-profile KB writes to (D335) ([#574](https://github.com/BeppeTemp/cartographer/issues/574)) ([c69834a](https://github.com/BeppeTemp/cartographer/commit/c69834a754a3aee8508c11ae031da20e798c3073))
* **kb_status:** say since when an empty usage store has had no report ([#576](https://github.com/BeppeTemp/cartographer/issues/576)) ([e20c04f](https://github.com/BeppeTemp/cartographer/commit/e20c04f367195008eba2d3c4e804ff193230d643))
* **lint:** accept artifact findings with lint_accept in instructions.md ([#572](https://github.com/BeppeTemp/cartographer/issues/572)) ([1d43839](https://github.com/BeppeTemp/cartographer/commit/1d43839dc409ea3ee110d702dd39a5127f5fd519))


### Bug Fixes

* **git:** apply the server git profile at mount instead of ignoring it ([#577](https://github.com/BeppeTemp/cartographer/issues/577)). Behaviour change: a server with `git.profile: server` (or `kbs[].git_profile: server`) used to run the local profile and push directly; it now writes through its working branch and PRs, and an incomplete server config, an empty token variable or a dirty clone stops startup naming the KB ([d1a2f3c](https://github.com/BeppeTemp/cartographer/commit/d1a2f3cd9064200199c0d46b1607f2309bbce705))
* **kb_status:** count every repairable finding in conformance.repairable ([#569](https://github.com/BeppeTemp/cartographer/issues/569)) ([821c766](https://github.com/BeppeTemp/cartographer/commit/821c7663ff23d8aa7f29bf55dba3a92c57414a87))

## [0.19.2](https://github.com/BeppeTemp/cartographer/compare/v0.19.1...v0.19.2) (2026-10-06)


### Bug Fixes

* **lint:** an MCP method in a skill is not a broken path ([#563](https://github.com/BeppeTemp/cartographer/issues/563)) ([c5cf802](https://github.com/BeppeTemp/cartographer/commit/c5cf802c6598ab5436c1742ac6ecebf10f0aa038))

## [0.19.1](https://github.com/BeppeTemp/cartographer/compare/v0.19.0...v0.19.1) (2026-10-06)


### Bug Fixes

* **lint:** a client's mcp__&lt;server&gt;__&lt;tool&gt; name is not a legacy prefix ([#561](https://github.com/BeppeTemp/cartographer/issues/561)) ([dca0969](https://github.com/BeppeTemp/cartographer/commit/dca0969ad8a9b5303b78fa78c6a45e604e3d5eb3))

## [0.19.0](https://github.com/BeppeTemp/cartographer/compare/v0.18.1...v0.19.0) (2026-10-06)


### ⚠ BREAKING CHANGES

* **config:** remove the deprecated D288 mount and tool-prefix knobs (D325) ([#559](https://github.com/BeppeTemp/cartographer/issues/559))

### Features

* **agents:** a plan-implementer subagent for Claude Code, Codex and Kiro (D327) ([#531](https://github.com/BeppeTemp/cartographer/issues/531)) ([37c79df](https://github.com/BeppeTemp/cartographer/commit/37c79df8844bcc97cdb2c3b4a789454082b56256))
* **client:** the sync timer installs itself when needed; kb create scaffolds instructions.md (D325) ([#560](https://github.com/BeppeTemp/cartographer/issues/560)) ([6a206e3](https://github.com/BeppeTemp/cartographer/commit/6a206e38ec2e14cd6e2a0d9c92bf147f40993fec))
* **config:** new maps demand index entries and a fresh install keeps a rotating audit log (D325) ([#547](https://github.com/BeppeTemp/cartographer/issues/547)) ([cc4aadd](https://github.com/BeppeTemp/cartographer/commit/cc4aaddcf11926d45dd96600775f481657ad0be0))
* **config:** remove the deprecated D288 mount and tool-prefix knobs (D325) ([#559](https://github.com/BeppeTemp/cartographer/issues/559)) ([bcd2538](https://github.com/BeppeTemp/cartographer/commit/bcd2538af98a0ce8a7e1f226a30ba2101fd7325b))
* **doctor:** the server maintains a KB by itself (D323) ([#558](https://github.com/BeppeTemp/cartographer/issues/558)) ([d01dd64](https://github.com/BeppeTemp/cartographer/commit/d01dd64ea2a98d01e380b72a8427ca781d1ff0d7))
* **graph:** a link to an expanded concept's index.md is the concept (D310) ([#555](https://github.com/BeppeTemp/cartographer/issues/555)) ([b778c5d](https://github.com/BeppeTemp/cartographer/commit/b778c5d49ba9993ac76d7558d4a803c1217c4ca5))
* **graph:** communities and link suggestions ignore boilerplate (D317) ([#536](https://github.com/BeppeTemp/cartographer/issues/536)) ([bd831a1](https://github.com/BeppeTemp/cartographer/commit/bd831a149101303689177088fe127b8dbe450158))
* **lint:** active means the page is valid everywhere; waiting work is declared (D321) ([#556](https://github.com/BeppeTemp/cartographer/issues/556)) ([bc75423](https://github.com/BeppeTemp/cartographer/commit/bc754234fdae74f7f1f9a9efe39b146700e401d2)), closes [#524](https://github.com/BeppeTemp/cartographer/issues/524)
* **lint:** broken shapes and template boilerplate are detected (D314) ([#544](https://github.com/BeppeTemp/cartographer/issues/544)) ([495df13](https://github.com/BeppeTemp/cartographer/commit/495df139f9bb7582aacb8e1c324220e26c58f280))
* **lint:** closed work is harvested and archived (D322) ([#557](https://github.com/BeppeTemp/cartographer/issues/557)) ([c8b77cd](https://github.com/BeppeTemp/cartographer/commit/c8b77cdf8f255c42d2b62106d7475a408bee1cdd))
* **lint:** every finding can be accepted, structural checks stop flagging structure (D313) ([#546](https://github.com/BeppeTemp/cartographer/issues/546)) ([2f85c49](https://github.com/BeppeTemp/cartographer/commit/2f85c4960cf6de62ae5c0597923de8b63f560429))
* **lint:** lint covers the KB's artifacts (D316) ([#539](https://github.com/BeppeTemp/cartographer/issues/539)) ([e769206](https://github.com/BeppeTemp/cartographer/commit/e769206f20f7244e6a9adc699c20a5320d5e39f6))
* **lint:** page names are linted (D315) ([#553](https://github.com/BeppeTemp/cartographer/issues/553)) ([005b7a2](https://github.com/BeppeTemp/cartographer/commit/005b7a2c298d32960be7b8ff975d88f9fe0182e5))
* **lint:** the lint tool filters by check and paginates (D324) ([#552](https://github.com/BeppeTemp/cartographer/issues/552)) ([fb05b97](https://github.com/BeppeTemp/cartographer/commit/fb05b97f9e17a5166b48b7d211df155bef5fd6bc))
* **mcp:** a write tells the agent what it broke (D312) ([#550](https://github.com/BeppeTemp/cartographer/issues/550)) ([5e73311](https://github.com/BeppeTemp/cartographer/commit/5e7331188d1bd2f2e44d27b61ef8a952aa7dab1d))
* **mcp:** tools an agent is told to call are listed and their answers parse (D318) ([#543](https://github.com/BeppeTemp/cartographer/issues/543)) ([4aad0ee](https://github.com/BeppeTemp/cartographer/commit/4aad0eeae335dcbec0359ba7bb5399d7f884b55b))
* **search:** search misses close by themselves (D319) ([#534](https://github.com/BeppeTemp/cartographer/issues/534)) ([93efff1](https://github.com/BeppeTemp/cartographer/commit/93efff14f63537c95db14202bbb3c0c22c8e6e27))
* **sync:** upgrades and client provisioning tell the user what changed (D320) ([#537](https://github.com/BeppeTemp/cartographer/issues/537)) ([d222973](https://github.com/BeppeTemp/cartographer/commit/d222973a368cef8a9292a82217db5ee5140911e0))
* **usage:** skill and agent usage is measured from client transcripts (D326) ([#545](https://github.com/BeppeTemp/cartographer/issues/545)) ([8ec9731](https://github.com/BeppeTemp/cartographer/commit/8ec97312abb47cc3cc8e2501ba56f2527ad798e0))


### Bug Fixes

* **git:** a conflict on a reserved file or a network failure never blocks writes (D311) ([#538](https://github.com/BeppeTemp/cartographer/issues/538)) ([969c999](https://github.com/BeppeTemp/cartographer/commit/969c999d405366922493e74dea519f6649917fbf))
* main back under the tool-description budget and with a fresh decisions index ([#540](https://github.com/BeppeTemp/cartographer/issues/540)) ([770e31f](https://github.com/BeppeTemp/cartographer/commit/770e31fe901fe746ed6e0636169eb8f9eeb3bd59))
* **readme:** a sharp hero and a feature list without an empty header ([#551](https://github.com/BeppeTemp/cartographer/issues/551)) ([ad179c6](https://github.com/BeppeTemp/cartographer/commit/ad179c6dc272a2c00e063926da2ee26fd3a9d6b6))
* **readme:** the hero is filmed in a headed window at Retina resolution ([#554](https://github.com/BeppeTemp/cartographer/issues/554)) ([edf2623](https://github.com/BeppeTemp/cartographer/commit/edf2623cae466a425d3b5255bdab8e128fb5b94d))
* **usage:** the transcript scan matches Windows paths in every spelling a client writes ([#548](https://github.com/BeppeTemp/cartographer/issues/548)) ([7229c1c](https://github.com/BeppeTemp/cartographer/commit/7229c1cf8aeae3a5fbfed487bfee52f233795c68))
* writes never corrupt frontmatter or drop graph edges (D309) ([#535](https://github.com/BeppeTemp/cartographer/issues/535)) ([9ea2242](https://github.com/BeppeTemp/cartographer/commit/9ea224260649d611ec786e6ec0e0aed5d76ea315))

## [0.18.1](https://github.com/BeppeTemp/cartographer/compare/v0.18.0...v0.18.1) (2026-10-04)


### Bug Fixes

* **web:** the Atlas sends same-origin credentials so an SSO proxy can front it ([#510](https://github.com/BeppeTemp/cartographer/issues/510)) ([686f0e3](https://github.com/BeppeTemp/cartographer/commit/686f0e3ce341fdc9c0a64bb460b441b6d68576fc))

## [0.18.0](https://github.com/BeppeTemp/cartographer/compare/v0.17.0...v0.18.0) (2026-10-02)


### ⚠ BREAKING CHANGES

* **mcp:** one routed topology for agent clients, binding in the URL (D288) ([#469](https://github.com/BeppeTemp/cartographer/issues/469))
* **mcp:** deleting a linked concept without force now fails.

### Features

* **atlas:** search, activity and artifacts in the Atlas; links-section lint ([#462](https://github.com/BeppeTemp/cartographer/issues/462)) ([c0db60f](https://github.com/BeppeTemp/cartographer/commit/c0db60fc11402cc7682d50bc7b222cbb53dd8c3d))
* **doctor:** a KB is kept by a budgeted loop the server proposes (D299) ([#494](https://github.com/BeppeTemp/cartographer/issues/494)) ([938b2ec](https://github.com/BeppeTemp/cartographer/commit/938b2ece4af5ed43b666780b0cb1f594ef9b4000))
* **doctor:** map titles are reviewed as one set and renamed through map_update (D304) ([#503](https://github.com/BeppeTemp/cartographer/issues/503)) ([eb41e93](https://github.com/BeppeTemp/cartographer/commit/eb41e93623d54e0a03ed6b09fb4a21963799511c))
* **doctor:** repair drifted KBs with kb_repair and signal the need in kb_status (D290) ([#472](https://github.com/BeppeTemp/cartographer/issues/472)) ([e9d51bc](https://github.com/BeppeTemp/cartographer/commit/e9d51bcb190109a53c483f7a9305eef5492f9eb4))
* **kb:** a KB stays cheap to read and to maintain (D301) ([#498](https://github.com/BeppeTemp/cartographer/issues/498)) ([b617986](https://github.com/BeppeTemp/cartographer/commit/b6179865af8946ed48b4688a7f084c0c24118afb))
* **lint:** a KB's values converge on its own vocabulary (D296) ([#490](https://github.com/BeppeTemp/cartographer/issues/490)) ([3a76e74](https://github.com/BeppeTemp/cartographer/commit/3a76e74c7c0d60b7225b086fd8db735c6c99036f)), closes [#483](https://github.com/BeppeTemp/cartographer/issues/483)
* **lint:** every finding is fixed or accepted, a map accepts a style once, isolated nodes are orphans (D306) ([#506](https://github.com/BeppeTemp/cartographer/issues/506)) ([4136235](https://github.com/BeppeTemp/cartographer/commit/4136235b1743fe339ca0023f5b047f389c61dfe5))
* **lint:** lint checks a KB against the current standard ([#466](https://github.com/BeppeTemp/cartographer/issues/466)) ([6a11172](https://github.com/BeppeTemp/cartographer/commit/6a11172bd4f6bc4395fb258141da0c4618fe4aaa))
* **lint:** lint findings are executable on real KBs (D295) ([#489](https://github.com/BeppeTemp/cartographer/issues/489)) ([7d39983](https://github.com/BeppeTemp/cartographer/commit/7d39983471f434863ebbf5545559e5db5aeead5c)), closes [#482](https://github.com/BeppeTemp/cartographer/issues/482)
* **lint:** lint sees a KB decay (D297) ([#491](https://github.com/BeppeTemp/cartographer/issues/491)) ([2131f8f](https://github.com/BeppeTemp/cartographer/commit/2131f8f005d1e573bdc79ca5d4fdaf81bbf72b5b)), closes [#484](https://github.com/BeppeTemp/cartographer/issues/484)
* **lint:** map contracts constrain field values and forbid fields ([#460](https://github.com/BeppeTemp/cartographer/issues/460)) ([2dfbe67](https://github.com/BeppeTemp/cartographer/commit/2dfbe67a864a94ca97ec5383c943efc17d8dd4e8)), closes [#441](https://github.com/BeppeTemp/cartographer/issues/441)
* **mcp:** a source ledger for ingested material, revisiting D28 (D278) ([#467](https://github.com/BeppeTemp/cartographer/issues/467)) ([2e2b06b](https://github.com/BeppeTemp/cartographer/commit/2e2b06b71b7f346ec140cf7c8a4a14c1ca837110))
* **mcp:** concept_delete refuses to break inbound links without force ([#451](https://github.com/BeppeTemp/cartographer/issues/451)) ([63be752](https://github.com/BeppeTemp/cartographer/commit/63be752557253b9bb1076f8a633651e1aa5d7fba)), closes [#437](https://github.com/BeppeTemp/cartographer/issues/437)
* **mcp:** concept_history and concept_read at a past revision ([#455](https://github.com/BeppeTemp/cartographer/issues/455)) ([d64c9e7](https://github.com/BeppeTemp/cartographer/commit/d64c9e734fbbf2a69690edd61d1a7372d9445e7d)), closes [#440](https://github.com/BeppeTemp/cartographer/issues/440)
* **mcp:** knowledge gaps as non-blocking contradiction kinds ([#454](https://github.com/BeppeTemp/cartographer/issues/454)) ([343f806](https://github.com/BeppeTemp/cartographer/commit/343f8062c204a86959b1654b87bf3c8d441fa62c)), closes [#439](https://github.com/BeppeTemp/cartographer/issues/439)
* **mcp:** one routed topology for agent clients, binding in the URL (D288) ([#469](https://github.com/BeppeTemp/cartographer/issues/469)) ([8da6022](https://github.com/BeppeTemp/cartographer/commit/8da6022a50daa5be7aecc973b395ca1a3ed6687a))
* **mcp:** the server builds the doctor's work list with kb_review (D298) ([#492](https://github.com/BeppeTemp/cartographer/issues/492)) ([5b19611](https://github.com/BeppeTemp/cartographer/commit/5b19611c4ff8b47eeb8fa021626df7d499088a41))
* **mcp:** work is a view over open states and unchecked items (D302) ([#499](https://github.com/BeppeTemp/cartographer/issues/499)) ([c737135](https://github.com/BeppeTemp/cartographer/commit/c737135dbf70e5ab6c74dede721817ae9eaea32f))
* **mcp:** writes carry a reason into the commit, and changes_since shows it ([#453](https://github.com/BeppeTemp/cartographer/issues/453)) ([a40edae](https://github.com/BeppeTemp/cartographer/commit/a40edaed25fe8437f264f773215a060977cb6ae6)), closes [#438](https://github.com/BeppeTemp/cartographer/issues/438)
* **provisioning:** Kiro gets a session-start sync hook (D300) ([#495](https://github.com/BeppeTemp/cartographer/issues/495)) ([5f9b484](https://github.com/BeppeTemp/cartographer/commit/5f9b484d716280ce6e3bfb0af5522cdc8396da35))
* **search:** a KB glossary expands search and flags forbidden terms ([#465](https://github.com/BeppeTemp/cartographer/issues/465)) ([20aa9ee](https://github.com/BeppeTemp/cartographer/commit/20aa9ee527b02927ea3f48e848f77e6a50171e12))
* **search:** index the text of concept assets into the owner (D277) ([#468](https://github.com/BeppeTemp/cartographer/issues/468)) ([46a946e](https://github.com/BeppeTemp/cartographer/commit/46a946e01c16f2b165b22cddc61c7457b465467c))
* **skills:** a generic kb-ingest skill for any primary source (D279) ([#470](https://github.com/BeppeTemp/cartographer/issues/470)) ([7246eea](https://github.com/BeppeTemp/cartographer/commit/7246eea502d03d85ab95c800162532779fadd6f4))
* **sync:** compact unresolved-placeholder warning and `paths ignore` ([#452](https://github.com/BeppeTemp/cartographer/issues/452)) ([7e01db1](https://github.com/BeppeTemp/cartographer/commit/7e01db16881b3d8ef46cd98645df5e2f3828f8c9)), closes [#433](https://github.com/BeppeTemp/cartographer/issues/433)


### Bug Fixes

* **atlas:** lint severity is a Health colour mode, and Work uses the page width ([#502](https://github.com/BeppeTemp/cartographer/issues/502)) ([912d78a](https://github.com/BeppeTemp/cartographer/commit/912d78a9e5ab23e4d50f3839cd030589e47f007b))
* **doctor:** what a first real kb-doctor session found (D305) ([#504](https://github.com/BeppeTemp/cartographer/issues/504)) ([cd4c3ca](https://github.com/BeppeTemp/cartographer/commit/cd4c3cad735d0530a29ab2a98f2a3ad789b27692))
* **hooks:** validate hook.json on write, report it at sync, lint it ([#459](https://github.com/BeppeTemp/cartographer/issues/459)) ([38a3997](https://github.com/BeppeTemp/cartographer/commit/38a39976b98f494494856436270028c10e151af3)), closes [#446](https://github.com/BeppeTemp/cartographer/issues/446)
* **lint:** a duplicated see-also link goes, and lint stops raising non-questions (D307) ([#507](https://github.com/BeppeTemp/cartographer/issues/507)) ([5295e1e](https://github.com/BeppeTemp/cartographer/commit/5295e1e3b3cfe5adc63de5f0134ecd191c4eb3d7))
* **mcp:** work_list counts open concepts apart from item-only entries, and a draft is not work by default ([#501](https://github.com/BeppeTemp/cartographer/issues/501)) ([ffa2c6c](https://github.com/BeppeTemp/cartographer/commit/ffa2c6c2f328cfe82e0011da905aa91a323f89aa))
* paths --help, cask upgrade caveat, Atlas reading panel, stale provisioning references ([#449](https://github.com/BeppeTemp/cartographer/issues/449)) ([08a84ae](https://github.com/BeppeTemp/cartographer/commit/08a84ae2766c2af56279a2d367a57681b6f1022d))
* **provisioning:** a project CLAUDE.md imports AGENTS.md instead of hiding it (D293) ([#480](https://github.com/BeppeTemp/cartographer/issues/480)) ([24ca96f](https://github.com/BeppeTemp/cartographer/commit/24ca96fcd8fc313d8bfac362466a0932bb201499)), closes [#476](https://github.com/BeppeTemp/cartographer/issues/476)
* **provisioning:** a restricted agent is never widened silently on other clients (D291) ([#471](https://github.com/BeppeTemp/cartographer/issues/471)) ([87d345d](https://github.com/BeppeTemp/cartographer/commit/87d345d97f120fadfce48d3adb5aab91c1a7815b))
* **provisioning:** report a dropped agent tools allow-list and let an agent opt out ([#456](https://github.com/BeppeTemp/cartographer/issues/456)) ([7857b9c](https://github.com/BeppeTemp/cartographer/commit/7857b9c0151805277f8b7cbb3017f6afd43c74ed)), closes [#447](https://github.com/BeppeTemp/cartographer/issues/447)
* **review:** a shared-origin zombie item is dismissed only on its origin ([#505](https://github.com/BeppeTemp/cartographer/issues/505)) ([1adf02d](https://github.com/BeppeTemp/cartographer/commit/1adf02dd7bfa37211ffc98339ebe5cd7a006e0fb))


### Performance Improvements

* **lint:** lint and kb_status stay fast on real KBs (D294) ([#488](https://github.com/BeppeTemp/cartographer/issues/488)) ([c93e9ce](https://github.com/BeppeTemp/cartographer/commit/c93e9ceb1135a2c2dde40319d9d643e6bf8d98d6))
* **mcp:** shorten tool descriptions and guard them with a size budget ([#473](https://github.com/BeppeTemp/cartographer/issues/473)) ([e092f72](https://github.com/BeppeTemp/cartographer/commit/e092f72acfca697da03df61e9526c05d070ac394))

## [0.17.0](https://github.com/BeppeTemp/cartographer/compare/v0.16.1...v0.17.0) (2026-09-24)


### ⚠ BREAKING CHANGES

* **mcp:** a caller parsing values from service_get(resolve_secrets: true) must pass reveal: true.

### Features

* **atlas:** the Observatory follows the rail's Map selection ([#397](https://github.com/BeppeTemp/cartographer/issues/397)) ([e0cb868](https://github.com/BeppeTemp/cartographer/commit/e0cb868cb341ae7a596d698e6327465a7f20164f))
* **cli:** cartographer setup — first run in one guided command (D253) ([#355](https://github.com/BeppeTemp/cartographer/issues/355)) ([c369ecf](https://github.com/BeppeTemp/cartographer/commit/c369ecf6374d401ace2d013b916f4841921bc5fc))
* **git:** KB writes follow the remote default branch (D264) ([#420](https://github.com/BeppeTemp/cartographer/issues/420)) ([164d457](https://github.com/BeppeTemp/cartographer/commit/164d457f4d3f6f16321d5cf556eb3a330a6fbe45))
* **graph:** server-side importance and communities (D244) ([#389](https://github.com/BeppeTemp/cartographer/issues/389)) ([d5b5d03](https://github.com/BeppeTemp/cartographer/commit/d5b5d0302b8c77dd6fba7c1493da07fd89049830))
* **install:** withdraw winget; Windows installs through install.ps1 (D252) ([#351](https://github.com/BeppeTemp/cartographer/issues/351)) ([59f72bb](https://github.com/BeppeTemp/cartographer/commit/59f72bb28d9c90796241c12dabd6b6452346e431))
* **lint:** structural checks and supersede relations ([#382](https://github.com/BeppeTemp/cartographer/issues/382)) ([dcee723](https://github.com/BeppeTemp/cartographer/commit/dcee7237fdf494ac1c5c4f4dd14e4c3cb68c579c))
* **mcp:** changes_since reports link changes (D250) ([#388](https://github.com/BeppeTemp/cartographer/issues/388)) ([f8621bd](https://github.com/BeppeTemp/cartographer/commit/f8621bd0e21ed4c42c2795b3d928df07620bd92f))
* **mcp:** graph retrieval tools — graph_context, link_suggest, graph_path ([#381](https://github.com/BeppeTemp/cartographer/issues/381)) ([6944c9f](https://github.com/BeppeTemp/cartographer/commit/6944c9f422687265144e1be510408cb81706691d))
* **mcp:** graph_neighbors walks the visible graph at any depth (D249) ([#387](https://github.com/BeppeTemp/cartographer/issues/387)) ([99cadd7](https://github.com/BeppeTemp/cartographer/commit/99cadd770e3a15251bcaa2da414e32c0b7dd92bd))
* **mcp:** service_get redacts resolved secrets unless reveal, and the audit records reveal (D261) ([#421](https://github.com/BeppeTemp/cartographer/issues/421)) ([40ece95](https://github.com/BeppeTemp/cartographer/commit/40ece95628b3993ce6ce481524b7b1dd74f2003d))
* **search:** break near-ties by centrality (D251) ([#390](https://github.com/BeppeTemp/cartographer/issues/390)) ([b32defd](https://github.com/BeppeTemp/cartographer/commit/b32defd77ca4bc792521f11889ea85175d0bc989))
* **search:** kb_status reports search misses (D247) ([#385](https://github.com/BeppeTemp/cartographer/issues/385)) ([e16cd31](https://github.com/BeppeTemp/cartographer/commit/e16cd31dd247360142b8199661e1aa3ecd7f02dd))
* **search:** weight titles and fold diacritics (D246) ([#384](https://github.com/BeppeTemp/cartographer/issues/384)) ([8c9c470](https://github.com/BeppeTemp/cartographer/commit/8c9c4709c3e5c1666c83c5d53840e321d9a0353f))
* **skills:** suggest the strongest model before a KB's first structure ([#398](https://github.com/BeppeTemp/cartographer/issues/398)) ([54f81fe](https://github.com/BeppeTemp/cartographer/commit/54f81feb72fc989acb88f0cdc7d437058d08b32a))
* **sync:** a KB declares its path placeholder registry (D263) ([#422](https://github.com/BeppeTemp/cartographer/issues/422)) ([f859bed](https://github.com/BeppeTemp/cartographer/commit/f859bed00e4e79bcd57c6e98e811d2b0531c8013))
* **sync:** continue past a KB that cannot be pulled ([#399](https://github.com/BeppeTemp/cartographer/issues/399)) ([8ca2bf0](https://github.com/BeppeTemp/cartographer/commit/8ca2bf05c405dc983f5173faa22caf4e97e1f44a))
* **sync:** path placeholders are visible, fully resolved and onboarded (D262) ([#419](https://github.com/BeppeTemp/cartographer/issues/419)) ([29bd0c1](https://github.com/BeppeTemp/cartographer/commit/29bd0c1726047069a1021446151b2dc500f28f66))
* **update:** agents are told when Cartographer is out of date (D254) ([#391](https://github.com/BeppeTemp/cartographer/issues/391)) ([49c2d53](https://github.com/BeppeTemp/cartographer/commit/49c2d53456c2ddacfb0499020cb92100d65f3dac))
* **web:** artifacts panel in the Atlas UI ([#379](https://github.com/BeppeTemp/cartographer/issues/379)) ([4ebb2e7](https://github.com/BeppeTemp/cartographer/commit/4ebb2e7b311e5ec2ffe94ace4755df30e4d87310))
* **web:** resizable reading panel in the Atlas UI ([#378](https://github.com/BeppeTemp/cartographer/issues/378)) ([d8dc149](https://github.com/BeppeTemp/cartographer/commit/d8dc149825ad76abba7752675c7150e4129fe566))


### Bug Fixes

* **assets:** 10 MiB git cap, and stray files no longer break lint (D270) ([#430](https://github.com/BeppeTemp/cartographer/issues/430)) ([a589d72](https://github.com/BeppeTemp/cartographer/commit/a589d725275222c8de5d867b4faa8486c2584a87))
* **git:** supply a committer identity with the author and surface initial-commit errors ([#417](https://github.com/BeppeTemp/cartographer/issues/417)) ([592003f](https://github.com/BeppeTemp/cartographer/commit/592003fa902006bb0f48856fb760ff96dc9d8c11))
* **kb:** link graph as a stat-validated in-memory cache ([#380](https://github.com/BeppeTemp/cartographer/issues/380)) ([f0d2f7e](https://github.com/BeppeTemp/cartographer/commit/f0d2f7e51ebf7fb84ed9528999fcf64ebc2b319d))
* **kb:** reserve the services namespace and make concept moves namespace-aware (D269) ([#428](https://github.com/BeppeTemp/cartographer/issues/428)) ([93ad5f9](https://github.com/BeppeTemp/cartographer/commit/93ad5f965ec043d9ebbeba555d7650afd9e0948a))
* **mcp:** concept_move rewrites only the pages that link to it (D248) ([#386](https://github.com/BeppeTemp/cartographer/issues/386)) ([2dec4ea](https://github.com/BeppeTemp/cartographer/commit/2dec4ea59cb18698eb0d76972892ab37f7ac7ce7))
* **provisioning:** write Claude Code hook commands with forward slashes on Windows ([#425](https://github.com/BeppeTemp/cartographer/issues/425)) ([5b1c203](https://github.com/BeppeTemp/cartographer/commit/5b1c203333443f2deee9a38b2d8e0bc7ce9708bb))
* **search:** indexes follow the files by validation (D245) ([#383](https://github.com/BeppeTemp/cartographer/issues/383)) ([0799e07](https://github.com/BeppeTemp/cartographer/commit/0799e070484ba5b7da52238b89d8227252ec269e))
* **service:** Windows restart and uninstall wait for the old server to exit ([#427](https://github.com/BeppeTemp/cartographer/issues/427)) ([b521436](https://github.com/BeppeTemp/cartographer/commit/b521436a3063149bf1e511cff51e4cdfae067e23))
* **setup:** small Windows setup defects from an end-to-end run ([#424](https://github.com/BeppeTemp/cartographer/issues/424)) ([f8f4bdb](https://github.com/BeppeTemp/cartographer/commit/f8f4bdb20f982944dd9f277bcc34fc63a6d90b02))
* **setup:** the local service ignores a CARTOGRAPHER_TOKENS meant for another server ([#423](https://github.com/BeppeTemp/cartographer/issues/423)) ([3851247](https://github.com/BeppeTemp/cartographer/commit/3851247a39518d85b7a71f18cc2272ef32883be4))
* **sops:** run sops in a hermetic environment (D260) ([#418](https://github.com/BeppeTemp/cartographer/issues/418)) ([bdd30e3](https://github.com/BeppeTemp/cartographer/commit/bdd30e38670004cd60a9746f83860d279a971138))
* **web:** a filtered-out selection no longer blanks the Atlas graph ([#376](https://github.com/BeppeTemp/cartographer/issues/376)) ([864e9b0](https://github.com/BeppeTemp/cartographer/commit/864e9b07d5240fef06898944bb12ba3261fd3c0d))


### Performance Improvements

* **server:** reads refresh the KB in the background instead of waiting ([#400](https://github.com/BeppeTemp/cartographer/issues/400)) ([f3a8bba](https://github.com/BeppeTemp/cartographer/commit/f3a8bbab581f595964fb81ca74d3960f530662a5))
* **sync:** pull the KBs' manifests concurrently ([#396](https://github.com/BeppeTemp/cartographer/issues/396)) ([224f442](https://github.com/BeppeTemp/cartographer/commit/224f442dd871b944f2e6541adf5b58d86b911220))

## [0.16.1](https://github.com/BeppeTemp/cartographer/compare/v0.16.0...v0.16.1) (2026-09-23)


### Bug Fixes

* **git:** bound the fetch and back reads off an unreachable remote ([#349](https://github.com/BeppeTemp/cartographer/issues/349)) ([9bf2521](https://github.com/BeppeTemp/cartographer/commit/9bf25215044f1e67d7858a7e8927b53aa50a550b))
* **web:** cover the graph while it builds and square up the KB picker ([#345](https://github.com/BeppeTemp/cartographer/issues/345)) ([61004b2](https://github.com/BeppeTemp/cartographer/commit/61004b26d54408fd5f4708effa725917f1b22988))
* **web:** draw the KB picker's menu instead of the native select ([#347](https://github.com/BeppeTemp/cartographer/issues/347)) ([426cf18](https://github.com/BeppeTemp/cartographer/commit/426cf184d2d010679e60628b01504f93a3099b3d))

## [0.16.0](https://github.com/BeppeTemp/cartographer/compare/v0.15.0...v0.16.0) (2026-09-23)


### Features

* **web:** the embedded Atlas UI ([#342](https://github.com/BeppeTemp/cartographer/issues/342)) ([990ff65](https://github.com/BeppeTemp/cartographer/commit/990ff65ecc7d8706f2d6f3c5a6dfe240a3b33119))


### Bug Fixes

* **provisioning:** sync migrates unchanged Codex hooks and keeps foreign tables ([#344](https://github.com/BeppeTemp/cartographer/issues/344)) ([0d87f76](https://github.com/BeppeTemp/cartographer/commit/0d87f767712a3567861a87e12a107238dbd8f29a))

## [0.15.0](https://github.com/BeppeTemp/cartographer/compare/v0.14.0...v0.15.0) (2026-09-22)


### Features

* **lint:** report concepts without a title as missing_title ([#324](https://github.com/BeppeTemp/cartographer/issues/324)) ([244c845](https://github.com/BeppeTemp/cartographer/commit/244c8453887a6cbd33c6fb0bb03acbe0b81522c0))
* **mcpserver:** concept_patch accepts a frontmatter-only change ([#325](https://github.com/BeppeTemp/cartographer/issues/325)) ([4094fa1](https://github.com/BeppeTemp/cartographer/commit/4094fa15113401bc7e7d7bdef97ae1658e5a4512))
* **mcpserver:** map_update changes a map's contract; lint every map index's dead links ([#326](https://github.com/BeppeTemp/cartographer/issues/326)) ([6952e58](https://github.com/BeppeTemp/cartographer/commit/6952e586b92bc192e9c56d34bea4b3d27125446e))
* **provisioning:** register Codex hooks in hooks.json (D230) ([#331](https://github.com/BeppeTemp/cartographer/issues/331)) ([4642b1e](https://github.com/BeppeTemp/cartographer/commit/4642b1eecc27a2e7af835cb589b0374596096bf4))


### Bug Fixes

* **client:** provision local clients with 127.0.0.1, not localhost (D231) ([#333](https://github.com/BeppeTemp/cartographer/issues/333)) ([7e10d23](https://github.com/BeppeTemp/cartographer/commit/7e10d235f74134b838ba8705687b3ea17ca59951))
* **service:** Windows serve task registers without administrator rights ([#334](https://github.com/BeppeTemp/cartographer/issues/334)) ([48871c1](https://github.com/BeppeTemp/cartographer/commit/48871c1b29cbcf5c6c901004ebfc484844908d63))
* **service:** Windows task XML names no encoding, so the task registers ([#332](https://github.com/BeppeTemp/cartographer/issues/332)) ([47b04a4](https://github.com/BeppeTemp/cartographer/commit/47b04a4166cf1cca0dfc461c83f76955ef34da4b))

## [0.14.0](https://github.com/BeppeTemp/cartographer/compare/v0.13.0...v0.14.0) (2026-09-18)


### Features

* **agents:** record which heuristic detected a provider ([#309](https://github.com/BeppeTemp/cartographer/issues/309)) ([cadd954](https://github.com/BeppeTemp/cartographer/commit/cadd954f267b1f9a4dbe5c35e3927f481e11aed1))
* **configurator:** Crush as a supported provider (D225) ([#314](https://github.com/BeppeTemp/cartographer/issues/314)) ([4dc73bb](https://github.com/BeppeTemp/cartographer/commit/4dc73bbcd5c194f0d20c73d17838b45d7b1ee846))
* **sync:** preflight the environment prerequisites and name the token variable (D222) ([#311](https://github.com/BeppeTemp/cartographer/issues/311)) ([cce1e70](https://github.com/BeppeTemp/cartographer/commit/cce1e70460584ba6641ef37923c363b2ed245973))


### Bug Fixes

* **agents:** size the provider column to the widest provider name ([#306](https://github.com/BeppeTemp/cartographer/issues/306)) ([586036c](https://github.com/BeppeTemp/cartographer/commit/586036c0001eb4597d560478044478d77f91d13e))
* **skill:** the ops skill and the agent install path know Windows ([#295](https://github.com/BeppeTemp/cartographer/issues/295)) ([84dcd30](https://github.com/BeppeTemp/cartographer/commit/84dcd30baa9191428e3183344f5bd61d538a98c9))
* **sync:** state the server change without recommending reconnect (D220) ([#307](https://github.com/BeppeTemp/cartographer/issues/307)) ([74b5c97](https://github.com/BeppeTemp/cartographer/commit/74b5c97db5b33276e4752f50cec715869d7b2379))

## [0.13.0](https://github.com/BeppeTemp/cartographer/compare/v0.12.4...v0.13.0) (2026-09-18)


### Features

* compile and gate Cartographer on Windows ([#290](https://github.com/BeppeTemp/cartographer/issues/290)) ([d07fbab](https://github.com/BeppeTemp/cartographer/commit/d07fbab4e307e18959cc0b47db7612615849bfdf))
* publish Windows artifacts and a winget manifest ([#294](https://github.com/BeppeTemp/cartographer/issues/294)) ([b9af16d](https://github.com/BeppeTemp/cartographer/commit/b9af16d9bdab1162a88bc3f1f02ac5e013136540)), closes [#289](https://github.com/BeppeTemp/cartographer/issues/289)
* reach client parity on Windows ([#292](https://github.com/BeppeTemp/cartographer/issues/292)) ([8a61672](https://github.com/BeppeTemp/cartographer/commit/8a61672bb54ebded9ff750f525cd499bddd03005))
* run the native service on Windows as a Scheduled Task ([#293](https://github.com/BeppeTemp/cartographer/issues/293)) ([de4a56f](https://github.com/BeppeTemp/cartographer/commit/de4a56f4faf15cbef4a0942d94fd0842340b86bf)), closes [#288](https://github.com/BeppeTemp/cartographer/issues/288)

## [0.12.4](https://github.com/BeppeTemp/cartographer/compare/v0.12.3...v0.12.4) (2026-09-14)


### Bug Fixes

* **skill:** validate a skill's frontmatter with the parser a client uses (D212) ([#282](https://github.com/BeppeTemp/cartographer/issues/282)) ([4d2e1f4](https://github.com/BeppeTemp/cartographer/commit/4d2e1f411821e503207fbec37e88a5d9582bf102))

## [0.12.3](https://github.com/BeppeTemp/cartographer/compare/v0.12.2...v0.12.3) (2026-09-14)


### Bug Fixes

* **mcp:** strip Mcp-Protocol-Version on notifications (D210) ([#277](https://github.com/BeppeTemp/cartographer/issues/277)) ([8547bba](https://github.com/BeppeTemp/cartographer/commit/8547bba5db479b8366a778074b22ab1b39a39316)), closes [#276](https://github.com/BeppeTemp/cartographer/issues/276)

## [0.12.2](https://github.com/BeppeTemp/cartographer/compare/v0.12.1...v0.12.2) (2026-09-13)


### Bug Fixes

* **mcpserver:** Antigravity Streamable HTTP Accept header and tool budget ([#273](https://github.com/BeppeTemp/cartographer/issues/273)) ([#274](https://github.com/BeppeTemp/cartographer/issues/274)) ([8b137b3](https://github.com/BeppeTemp/cartographer/commit/8b137b3c0b7938b5d1aad6214a102f1725cc42d5))

## [0.12.1](https://github.com/BeppeTemp/cartographer/compare/v0.12.0...v0.12.1) (2026-09-12)


### Bug Fixes

* **release:** the Cask uses postflight_steps; sync repairs a stale local service (D199) ([#272](https://github.com/BeppeTemp/cartographer/issues/272)) ([f23d5ce](https://github.com/BeppeTemp/cartographer/commit/f23d5ceac0df3665aaddac22b58bc78036049056))

## [0.12.0](https://github.com/BeppeTemp/cartographer/compare/v0.11.0...v0.12.0) (2026-09-11)


### ⚠ BREAKING CHANGES

* **skill:** one validator for the MCP channel and the git one (D191) ([#257](https://github.com/BeppeTemp/cartographer/issues/257))
* **client:** choose the KBs before the first connect writes anything (D190) ([#256](https://github.com/BeppeTemp/cartographer/issues/256))
* **control-plane:** gate_check and lint report what can act on the verdict (D186) ([#254](https://github.com/BeppeTemp/cartographer/issues/254))
* **control-plane:** the read path stops sending the same bytes twice (D185) ([#253](https://github.com/BeppeTemp/cartographer/issues/253))

### Features

* **client:** choose the KBs before the first connect writes anything (D190) ([#256](https://github.com/BeppeTemp/cartographer/issues/256)) ([45258c1](https://github.com/BeppeTemp/cartographer/commit/45258c1a92422e505379958c3f8f4866b9d8c644))
* **configurator:** add Antigravity provider (D194) ([#239](https://github.com/BeppeTemp/cartographer/issues/239)) ([513cee7](https://github.com/BeppeTemp/cartographer/commit/513cee7f073e80ae2c588d10fc60f87b1f3f0b66))
* **control-plane:** gate_check and lint report what can act on the verdict (D186) ([#254](https://github.com/BeppeTemp/cartographer/issues/254)) ([3e2e683](https://github.com/BeppeTemp/cartographer/commit/3e2e683e755106a4ed1abd24acf3249f1a4b591c))
* **control-plane:** the read path stops sending the same bytes twice (D185) ([#253](https://github.com/BeppeTemp/cartographer/issues/253)) ([9558c8a](https://github.com/BeppeTemp/cartographer/commit/9558c8a1cfcf23602c0816125679443968dddf0c))
* **provisioning:** detect conflicting session-global directives declared by two KBs (D183) ([#238](https://github.com/BeppeTemp/cartographer/issues/238)) ([d24d587](https://github.com/BeppeTemp/cartographer/commit/d24d587b28e9d30da9b7a250aece9bdc00c03000))
* **skill:** one validator for the MCP channel and the git one (D191) ([#257](https://github.com/BeppeTemp/cartographer/issues/257)) ([cdcc1f6](https://github.com/BeppeTemp/cartographer/commit/cdcc1f615d62eba0dc81d0cb9b204a895be28973))
* **sync:** Kiro receives subagents; its hooks are documented but not shipped (D195) ([#264](https://github.com/BeppeTemp/cartographer/issues/264)) ([5faa87f](https://github.com/BeppeTemp/cartographer/commit/5faa87fbe564a4cbad2e6fc2f7e70a3191475962))
* **sync:** workspace-scoped artifact projection (D193) ([#263](https://github.com/BeppeTemp/cartographer/issues/263)) ([8c86c66](https://github.com/BeppeTemp/cartographer/commit/8c86c66d039d0409b56257535d39acd54a0981f1))
* **transport:** one tool surface for a multi-KB server (D187) ([#261](https://github.com/BeppeTemp/cartographer/issues/261)) ([28f7a33](https://github.com/BeppeTemp/cartographer/commit/28f7a33dcf6e0787f49aa3035275852e7a9e46c5))


### Bug Fixes

* **cli:** report the revision each provider recorded, not the one sync fetched (D184) ([#236](https://github.com/BeppeTemp/cartographer/issues/236)) ([fbdfc8b](https://github.com/BeppeTemp/cartographer/commit/fbdfc8b91c9335bd9bf2234b4ad9b27ea1f0df2b))
* **configurator:** stop reporting shadowed instructions as installed (D189) ([#255](https://github.com/BeppeTemp/cartographer/issues/255)) ([e69f0d8](https://github.com/BeppeTemp/cartographer/commit/e69f0d8dfa8cff8e50f03e83d6b6e5e885606d52))
* **release:** onboarding and release hygiene, and retire D188 (D192) ([#258](https://github.com/BeppeTemp/cartographer/issues/258)) ([c25051b](https://github.com/BeppeTemp/cartographer/commit/c25051b7b934edfeba3f00bd6e33832ee9e5a41b))

## [0.11.0](https://github.com/BeppeTemp/cartographer/compare/v0.10.0...v0.11.0) (2026-09-08)


### Features

* **cli:** add `kb rename` — offline, bounded, with an identity preflight (D177) ([#226](https://github.com/BeppeTemp/cartographer/issues/226)) ([3d05b04](https://github.com/BeppeTemp/cartographer/commit/3d05b04065b7aaf99b786b57fcd76a938031b3e5))
* **cli:** bounded kb clone, correct local target, and a read-only kb list (D173) ([#225](https://github.com/BeppeTemp/cartographer/issues/225)) ([2a1ab07](https://github.com/BeppeTemp/cartographer/commit/2a1ab078bf6e85fc2acc6eb10da314d2b3319ee2))
* **client:** per-provider KB binding model and `cartographer client` (D169) ([#217](https://github.com/BeppeTemp/cartographer/issues/217)) ([928ffea](https://github.com/BeppeTemp/cartographer/commit/928ffea905d61b3b86b6be0820088ff839106523)), closes [#206](https://github.com/BeppeTemp/cartographer/issues/206)
* **sync:** project only a provider's bound KBs, selecting before the merge (D170) ([#220](https://github.com/BeppeTemp/cartographer/issues/220)) ([33fb185](https://github.com/BeppeTemp/cartographer/commit/33fb1859cd365ab357964f2589a95325633d8dca))
* **sync:** refuse a cross-KB artifact collision instead of resolving it silently (D171) ([#219](https://github.com/BeppeTemp/cartographer/issues/219)) ([a18d05e](https://github.com/BeppeTemp/cartographer/commit/a18d05ef28e79dc7e425bfc33f94206bc15864a5)), closes [#208](https://github.com/BeppeTemp/cartographer/issues/208)
* **tui:** binding-aware dashboard that says when it does not know (D175) ([#229](https://github.com/BeppeTemp/cartographer/issues/229)) ([157b5f7](https://github.com/BeppeTemp/cartographer/commit/157b5f70ac20950ecc1223d8d5cdaaef43a7efe9))


### Bug Fixes

* **auth:** strict validation of the effective authentication configuration (D179) ([#221](https://github.com/BeppeTemp/cartographer/issues/221)) ([5a0b934](https://github.com/BeppeTemp/cartographer/commit/5a0b934eefe8046e313b8c1bcae489a7f90c1af8))
* **client:** persist search_depth instead of round-tripping it through Extra (D180) ([#222](https://github.com/BeppeTemp/cartographer/issues/222)) ([f3ab127](https://github.com/BeppeTemp/cartographer/commit/f3ab1273b1cd0fa544a3fd0e5c583c7844a5a408))
* **cli:** report the local service's observable state, not a verdict on nothing (D174) ([#224](https://github.com/BeppeTemp/cartographer/issues/224)) ([91cac27](https://github.com/BeppeTemp/cartographer/commit/91cac27e69fbda05d33bc8bbbda17580d3cc5141))
* **provisioning:** attribute and order the per-KB instruction sections (D182) ([#234](https://github.com/BeppeTemp/cartographer/issues/234)) ([112b1f0](https://github.com/BeppeTemp/cartographer/commit/112b1f011e4c9875d3ff579f7f4ec0fa7e09ccef))
* **provisioning:** remove the files an artifact no longer owns (D178) ([#228](https://github.com/BeppeTemp/cartographer/issues/228)) ([125be98](https://github.com/BeppeTemp/cartographer/commit/125be98625dc0b6fa0af97639db6f11cec0c9a06))
* **repoindex:** validate cached clone paths and invalidate on roots change (D181) ([#232](https://github.com/BeppeTemp/cartographer/issues/232)) ([03c25e5](https://github.com/BeppeTemp/cartographer/commit/03c25e5bca1f8b2e025c7fac8edf490df8281815))
* **server:** gate multi-KB readiness on the audit sink (D176) ([#223](https://github.com/BeppeTemp/cartographer/issues/223)) ([722d06f](https://github.com/BeppeTemp/cartographer/commit/722d06f5520a59e7d3c9ec4c7b1eccd2c3bec34a))
* **sync:** order the writes, checkpoint per provider, and serialize client state (D172) ([#227](https://github.com/BeppeTemp/cartographer/issues/227)) ([ae4ce52](https://github.com/BeppeTemp/cartographer/commit/ae4ce528ffa7a70a4355eea8d6221982149f400c))

## [0.10.0](https://github.com/BeppeTemp/cartographer/compare/v0.9.0...v0.10.0) (2026-09-06)


### ⚠ BREAKING CHANGES

* clients must be upgraded before the server. The released v0.9.0 CLI stops working against this server for two independent reasons: the SDK's Streamable HTTP transport rejects a POST whose Accept header does not name both application/json and text/event-stream (the old client sends no Accept at all), and server/discover — which the client's control plane uses for status and sync — exists only in the 2026-07-28 era and answers -32601 to a handshake-era request. The new client against a v0.9.0 server was verified working, so upgrading clients first is safe; the reverse order is not. Also removed: the non-standard notifications/skills/list_changed. stdio is now a session and the server tears down on EOF, so `echo … | cartographer serve` races its own response; hold stdin open instead.

### Features

* serve MCP through the official Go SDK, after a full-repository audit ([#204](https://github.com/BeppeTemp/cartographer/issues/204)) ([bf9ce31](https://github.com/BeppeTemp/cartographer/commit/bf9ce317b6d2a3fcde15113dbef05452ebc872b4))

## [0.9.0](https://github.com/BeppeTemp/cartographer/compare/v0.8.3...v0.9.0) (2026-08-28)


### ⚠ BREAKING CHANGES

* **mcp:** derive a tool prefix for every mounted KB by default ([#197](https://github.com/BeppeTemp/cartographer/issues/197))

### Features

* **doctor:** backfill managed-file hashes in place with --repair-hashes ([#198](https://github.com/BeppeTemp/cartographer/issues/198)) ([2f98233](https://github.com/BeppeTemp/cartographer/commit/2f98233d2a54c1891c9d6c0bc5f4e2a019f82b6d)), closes [#178](https://github.com/BeppeTemp/cartographer/issues/178)
* **git:** advisory KB lock, rebase-state refusal and a reindex hint after import ([#201](https://github.com/BeppeTemp/cartographer/issues/201)) ([eff9aea](https://github.com/BeppeTemp/cartographer/commit/eff9aea2dccc253ecb7288df77374ccb9eddb451)), closes [#176](https://github.com/BeppeTemp/cartographer/issues/176)
* **kb:** complete the concept refactor primitives with merge, collapse and a complete move ([#202](https://github.com/BeppeTemp/cartographer/issues/202)) ([22fe09c](https://github.com/BeppeTemp/cartographer/commit/22fe09c5d8276dff1e6a9ee1c27367a9fdf7ece3)), closes [#181](https://github.com/BeppeTemp/cartographer/issues/181)
* **lint:** per-concept lint_ignore, home-anchored allow prefixes and related size thresholds ([#200](https://github.com/BeppeTemp/cartographer/issues/200)) ([640f521](https://github.com/BeppeTemp/cartographer/commit/640f5215dc4ae839b086143f9e2df0dfb9ce4930)), closes [#180](https://github.com/BeppeTemp/cartographer/issues/180)
* **mcp:** derive a tool prefix for every mounted KB by default ([#197](https://github.com/BeppeTemp/cartographer/issues/197)) ([18db936](https://github.com/BeppeTemp/cartographer/commit/18db9361437c752a84681079d85564e146fc1fe9)), closes [#174](https://github.com/BeppeTemp/cartographer/issues/174)
* **mcp:** report each KB's capabilities and mount provenance ([#195](https://github.com/BeppeTemp/cartographer/issues/195)) ([3a18aa1](https://github.com/BeppeTemp/cartographer/commit/3a18aa105454a7987ef312b290fa1fb409a2312f)), closes [#172](https://github.com/BeppeTemp/cartographer/issues/172)
* **okf:** multi-line flow lists, literal placeholders, configurable repo depth and --map prefixes ([#203](https://github.com/BeppeTemp/cartographer/issues/203)) ([1342ce5](https://github.com/BeppeTemp/cartographer/commit/1342ce5447ebec55e2a4ce694e412464a199a6e7)), closes [#183](https://github.com/BeppeTemp/cartographer/issues/183)


### Bug Fixes

* **client:** share the sync-timer check between doctor and the connect/status hint ([#188](https://github.com/BeppeTemp/cartographer/issues/188)) ([6592bc2](https://github.com/BeppeTemp/cartographer/commit/6592bc208a1dff4d28811de92b87b9922d4f9174)), closes [#184](https://github.com/BeppeTemp/cartographer/issues/184)
* **kb:** skip code spans when extracting links, support labelled wiki-links and extensionless assets ([#193](https://github.com/BeppeTemp/cartographer/issues/193)) ([e95787f](https://github.com/BeppeTemp/cartographer/commit/e95787f25dd8ab52927d10f3640872cc87a89c6a)), closes [#171](https://github.com/BeppeTemp/cartographer/issues/171)
* **lint:** resolve relative links against the file, and targets through the concept resolver ([#191](https://github.com/BeppeTemp/cartographer/issues/191)) ([3ede428](https://github.com/BeppeTemp/cartographer/commit/3ede4282a6ef6eded9edf26880a8d238c9637d64)), closes [#170](https://github.com/BeppeTemp/cartographer/issues/170)
* **mcp:** enforce tool-prefix uniqueness and align the client warning with the server ([#196](https://github.com/BeppeTemp/cartographer/issues/196)) ([8b858f5](https://github.com/BeppeTemp/cartographer/commit/8b858f558499cf6fe844afae40123a638cdd7d4d)), closes [#173](https://github.com/BeppeTemp/cartographer/issues/173)
* **mcp:** name the resource in artifact and asset commit subjects ([#186](https://github.com/BeppeTemp/cartographer/issues/186)) ([b7c5f99](https://github.com/BeppeTemp/cartographer/commit/b7c5f999bb0312383bdbe28598194fcdf242ee27)), closes [#185](https://github.com/BeppeTemp/cartographer/issues/185)
* **provisioning:** refuse a symlinked destination instead of writing through it ([#190](https://github.com/BeppeTemp/cartographer/issues/190)) ([2170fe4](https://github.com/BeppeTemp/cartographer/commit/2170fe4d3be8407e0d03b1df74783bc815fc5c51)), closes [#169](https://github.com/BeppeTemp/cartographer/issues/169)
* **secrets:** match type Service case-insensitively and redact secret_resolve by default ([#192](https://github.com/BeppeTemp/cartographer/issues/192)) ([11d67ec](https://github.com/BeppeTemp/cartographer/commit/11d67ecaedeef38d6d4c556b5f0c4a62686068a3)), closes [#179](https://github.com/BeppeTemp/cartographer/issues/179)
* **service:** set PATH, keep the job registered on stop, keep the scaffold when kb create cannot push ([#189](https://github.com/BeppeTemp/cartographer/issues/189)) ([d6f274a](https://github.com/BeppeTemp/cartographer/commit/d6f274a2adb8c65881b842dff92bd404b9ee580b)), closes [#177](https://github.com/BeppeTemp/cartographer/issues/177)
* **sync:** the steering block names the subagents this client actually received ([#199](https://github.com/BeppeTemp/cartographer/issues/199)) ([eadc34e](https://github.com/BeppeTemp/cartographer/commit/eadc34ef2457b85a9644944b6a027ce3ff0772ec)), closes [#175](https://github.com/BeppeTemp/cartographer/issues/175)

## [0.8.3](https://github.com/BeppeTemp/cartographer/compare/v0.8.2...v0.8.3) (2026-08-28)


### Bug Fixes

* **sync:** scope sync's MCP-entry line like connect's (D147) ([#167](https://github.com/BeppeTemp/cartographer/issues/167)) ([5688873](https://github.com/BeppeTemp/cartographer/commit/5688873c7f526e7423be9e633492e15a7ae26700))

## [0.8.2](https://github.com/BeppeTemp/cartographer/compare/v0.8.1...v0.8.2) (2026-08-28)


### Bug Fixes

* **client:** report writes that happened, not writes intended (D147) ([#164](https://github.com/BeppeTemp/cartographer/issues/164)) ([2e62a07](https://github.com/BeppeTemp/cartographer/commit/2e62a072d5cf210c026101774acdf978bdcc2305))
* **sync:** verify artifact existence without a recorded hash (D146) ([#163](https://github.com/BeppeTemp/cartographer/issues/163)) ([2132571](https://github.com/BeppeTemp/cartographer/commit/2132571b14f085a0fefa724bfb94e56c24ba9814))

## [0.8.1](https://github.com/BeppeTemp/cartographer/compare/v0.8.0...v0.8.1) (2026-08-27)


### Bug Fixes

* **agents:** detect Kiro from its standalone CLI binary ([#158](https://github.com/BeppeTemp/cartographer/issues/158)) ([237a086](https://github.com/BeppeTemp/cartographer/commit/237a086155067a17cd996722a7c15cbe5c3b0d01))
* **doctor:** name the command that actually clears an unverifiable entry ([#160](https://github.com/BeppeTemp/cartographer/issues/160)) ([9c5f8ad](https://github.com/BeppeTemp/cartographer/commit/9c5f8ad25ee67aaacf0963f4999e56d4f3530244))

## [0.8.0](https://github.com/BeppeTemp/cartographer/compare/v0.7.0...v0.8.0) (2026-08-27)


### ⚠ BREAKING CHANGES

* **search:** consolidate index_rebuild into reindex (D136) ([#148](https://github.com/BeppeTemp/cartographer/issues/148))
* **search:** remove semantic search and the Ollama embedding backend (D135) ([#147](https://github.com/BeppeTemp/cartographer/issues/147))

### Features

* **client:** doctor diagnoses client residues and drift (D143) ([#156](https://github.com/BeppeTemp/cartographer/issues/156)) ([cb5c13e](https://github.com/BeppeTemp/cartographer/commit/cb5c13e6e705656b0a27eb2c2063afe2e3efbfe4)), closes [#141](https://github.com/BeppeTemp/cartographer/issues/141)
* **client:** hermes as a supported provider with inbox skill delivery (D141) ([#154](https://github.com/BeppeTemp/cartographer/issues/154)) ([69d0cab](https://github.com/BeppeTemp/cartographer/commit/69d0cabf9d77c29171de9a223b3d70663255615a)), closes [#139](https://github.com/BeppeTemp/cartographer/issues/139)
* **client:** reconnect rebuilds a client configuration after a server upgrade (D142) ([#155](https://github.com/BeppeTemp/cartographer/issues/155)) ([1d79535](https://github.com/BeppeTemp/cartographer/commit/1d7953520d936c7d7bddc9b45d3ac6bf98384d68)), closes [#140](https://github.com/BeppeTemp/cartographer/issues/140)
* **client:** scheduled sync trigger for clients with no session hook (D140) ([#152](https://github.com/BeppeTemp/cartographer/issues/152)) ([56f8bad](https://github.com/BeppeTemp/cartographer/commit/56f8bad0075755de2cecbc14db9beaf6ea292e77))
* **mcp:** kb_status reports the KB's replication state (D145) ([#144](https://github.com/BeppeTemp/cartographer/issues/144)) ([e01a08c](https://github.com/BeppeTemp/cartographer/commit/e01a08ca46b2cdcee0aed0ab200a0b264b392976))
* **mcp:** make the D102 tool-prefix mitigation reach the agent (D144) ([#146](https://github.com/BeppeTemp/cartographer/issues/146)) ([b6ed6fd](https://github.com/BeppeTemp/cartographer/commit/b6ed6fd2f163eb888ff9efb980020d913d057b1c))
* **search:** consolidate index_rebuild into reindex (D136) ([#148](https://github.com/BeppeTemp/cartographer/issues/148)) ([cb9b0ef](https://github.com/BeppeTemp/cartographer/commit/cb9b0ef8a44d4756d354e96444f4f7497a49251c))
* **search:** remove semantic search and the Ollama embedding backend (D135) ([#147](https://github.com/BeppeTemp/cartographer/issues/147)) ([499f8aa](https://github.com/BeppeTemp/cartographer/commit/499f8aa03385ae713118673a292a3b03e2373bbf))
* **sync:** stamp provenance on materialized skills and agents (D138) ([#150](https://github.com/BeppeTemp/cartographer/issues/150)) ([54bce3f](https://github.com/BeppeTemp/cartographer/commit/54bce3f77d34706b5d100d6abb02739d23555bd9))
* **sync:** verify managed artifacts on disk and restore what diverged (D139) ([#151](https://github.com/BeppeTemp/cartographer/issues/151)) ([39f067f](https://github.com/BeppeTemp/cartographer/commit/39f067f4035aaf52df26ff2abd0d7985da21a45a))

## [0.7.0](https://github.com/BeppeTemp/cartographer/compare/v0.6.1...v0.7.0) (2026-08-26)


### ⚠ BREAKING CHANGES

* **cli:** require a git remote for `kb create` ([#131](https://github.com/BeppeTemp/cartographer/issues/131))

### Features

* **cli:** require a git remote for `kb create` ([#131](https://github.com/BeppeTemp/cartographer/issues/131)) ([69f21cc](https://github.com/BeppeTemp/cartographer/commit/69f21ccc45744845cd0e7c6662043f020ace9aad))

## [0.6.1](https://github.com/BeppeTemp/cartographer/compare/v0.6.0...v0.6.1) (2026-08-17)


### Bug Fixes

* **mcpserver:** select the protocol era by header value, not presence ([#127](https://github.com/BeppeTemp/cartographer/issues/127)) ([d295c8e](https://github.com/BeppeTemp/cartographer/commit/d295c8e608db437c999ad7fa33c623bf4c29cffb))

## [0.6.0](https://github.com/BeppeTemp/cartographer/compare/v0.5.0...v0.6.0) (2026-08-17)


### Features

* **kb_status:** roll up concepts by status ([#124](https://github.com/BeppeTemp/cartographer/issues/124)) ([65057e9](https://github.com/BeppeTemp/cartographer/commit/65057e9a8784cc4c80fad43be4c37dbbf1759bfe))
* **mcp:** report protocol era and client identity of connected clients (D129) ([#123](https://github.com/BeppeTemp/cartographer/issues/123)) ([a59387a](https://github.com/BeppeTemp/cartographer/commit/a59387a24c66cbded66c93079af916cda8640abd))
* **mcp:** serve the 2026-07-28 revision alongside the handshake era (D128) ([#120](https://github.com/BeppeTemp/cartographer/issues/120)) ([d73e0bf](https://github.com/BeppeTemp/cartographer/commit/d73e0bf8f6f29057495bb70fe25e644a6580ddd7))


### Bug Fixes

* **mcpserver:** audit authorization denials and drop the unwired handler layer ([#125](https://github.com/BeppeTemp/cartographer/issues/125)) ([19f8b60](https://github.com/BeppeTemp/cartographer/commit/19f8b6048387414cd000958c0438e9686152b4c5))

## [0.5.0](https://github.com/BeppeTemp/cartographer/compare/v0.4.0...v0.5.0) (2026-08-04)


### Features

* **control-plane:** curate root and Map indexes safely through MCP ([#111](https://github.com/BeppeTemp/cartographer/issues/111)) ([3dcdfbe](https://github.com/BeppeTemp/cartographer/commit/3dcdfbe107631808f1c20ead238ab16038fae613))
* **control-plane:** expose read-only governance tools to descriptor-bound agents ([#112](https://github.com/BeppeTemp/cartographer/issues/112)) ([ddb4f88](https://github.com/BeppeTemp/cartographer/commit/ddb4f88b19335945fd03b48f3cab631b12fe6d0b))
* **data-plane:** add atomic multi-concept mutation batches via concept_batch (D125) ([#114](https://github.com/BeppeTemp/cartographer/issues/114)) ([b4227fe](https://github.com/BeppeTemp/cartographer/commit/b4227fe559bfdb7d0c44246c84f548623b1fb9b2))
* **data-plane:** distinguish client-local paths from operational paths in machine_path lint (D124) ([#113](https://github.com/BeppeTemp/cartographer/issues/113)) ([1cbfeee](https://github.com/BeppeTemp/cartographer/commit/1cbfeee4eadbee6b34cbceba57e0bf6388db9007))


### Bug Fixes

* **configurator:** preserve Codex-owned tables written inside a managed block ([#108](https://github.com/BeppeTemp/cartographer/issues/108)) ([f903daa](https://github.com/BeppeTemp/cartographer/commit/f903daab3df78b5134cf517d4f445b7ed875db3a))
* **provisioning:** adopt Codex hook registrations with inline commands ([#110](https://github.com/BeppeTemp/cartographer/issues/110)) ([d26f60a](https://github.com/BeppeTemp/cartographer/commit/d26f60aead594bc5881481f6f6e6823f3c0d8378))

## [0.4.0](https://github.com/BeppeTemp/cartographer/compare/v0.3.1...v0.4.0) (2026-07-31)


### Features

* add backlinks and frontmatter facets ([#80](https://github.com/BeppeTemp/cartographer/issues/80)) ([e5f1fd9](https://github.com/BeppeTemp/cartographer/commit/e5f1fd9412190ed0a2ba6a8fa8e31b6543a43e45)), closes [#71](https://github.com/BeppeTemp/cartographer/issues/71)
* add concept assets ([#78](https://github.com/BeppeTemp/cartographer/issues/78)) ([4061f47](https://github.com/BeppeTemp/cartographer/commit/4061f47d0a900e52616d45fe3574a0fbceb8df07))
* add declarative lint contracts ([#79](https://github.com/BeppeTemp/cartographer/issues/79)) ([88f3532](https://github.com/BeppeTemp/cartographer/commit/88f3532166f93736b93120377deaf5750529b876))
* add KB concept templates ([#81](https://github.com/BeppeTemp/cartographer/issues/81)) ([44e5511](https://github.com/BeppeTemp/cartographer/commit/44e5511ce8bfc3d22933f16eec8dd874fdc2e18b))
* **audit:** complete the operational audit and compliance controls ([#96](https://github.com/BeppeTemp/cartographer/issues/96)) ([472d816](https://github.com/BeppeTemp/cartographer/commit/472d81670db3364c8f12eb2c91a38c5fe30105f4))
* **auth:** add fine-grained RBAC and permission-aware retrieval ([#95](https://github.com/BeppeTemp/cartographer/issues/95)) ([ecc774c](https://github.com/BeppeTemp/cartographer/commit/ecc774c61b7dbad2441df4686bc54d7ee62e5429))
* gate MCP artifacts with hash-bound approvals ([#90](https://github.com/BeppeTemp/cartographer/issues/90)) ([7747341](https://github.com/BeppeTemp/cartographer/commit/774734177b9d24a8d7b4f58b11a77bf3c8889f42))
* **git:** add the server Git profile with working-branch pull requests ([#94](https://github.com/BeppeTemp/cartographer/issues/94)) ([ddc6c09](https://github.com/BeppeTemp/cartographer/commit/ddc6c0939d5f592598709a18402185e1e3ba0f4a))
* preserve executable and binary provisioning artifacts ([#77](https://github.com/BeppeTemp/cartographer/issues/77)) ([acdc751](https://github.com/BeppeTemp/cartographer/commit/acdc751717f656ca2859e549a362492be0f1f335))
* **service:** make native local upgrades restart and repair agents transparently ([#98](https://github.com/BeppeTemp/cartographer/issues/98)) ([d8eff03](https://github.com/BeppeTemp/cartographer/commit/d8eff03a40c0e48d138476222f09dfeb1129ab6c))
* support nested and writable SOPS secrets ([#76](https://github.com/BeppeTemp/cartographer/issues/76)) ([fc7d1dc](https://github.com/BeppeTemp/cartographer/commit/fc7d1dcad81cc7c25c6f5c14b1142470df0fdc86))
* **sync:** provision stdio MCP servers and environment references ([#93](https://github.com/BeppeTemp/cartographer/issues/93)) ([35f9acb](https://github.com/BeppeTemp/cartographer/commit/35f9acb0e84c8ec119944d120c971a0a337aacae))
* unify CLI and TUI user experience ([#86](https://github.com/BeppeTemp/cartographer/issues/86)) ([a999b99](https://github.com/BeppeTemp/cartographer/commit/a999b99f8850e06ba07375353d783329720abd74))
* verify provisioning artifacts cryptographically ([#89](https://github.com/BeppeTemp/cartographer/issues/89)) ([f498155](https://github.com/BeppeTemp/cartographer/commit/f4981550d8febfb17c0e1ae343dab566148222f3))


### Bug Fixes

* **client:** discover the per-KB tool prefix instead of deriving it ([#97](https://github.com/BeppeTemp/cartographer/issues/97)) ([72726aa](https://github.com/BeppeTemp/cartographer/commit/72726aa9ea40ef2736df740bba893d59a0046797))
* **client:** propagate MCP trust states to status and TUI output ([#92](https://github.com/BeppeTemp/cartographer/issues/92)) ([61994c4](https://github.com/BeppeTemp/cartographer/commit/61994c4c5a0fcbe0291bdac70dd983af5c9db197))
* move local defaults off port 8080 ([#85](https://github.com/BeppeTemp/cartographer/issues/85)) ([cc967f5](https://github.com/BeppeTemp/cartographer/commit/cc967f5f08839f5f29f6e03d15e72f9fb710ac15)), closes [#82](https://github.com/BeppeTemp/cartographer/issues/82)
* surface git push failures and resolve commit identity ([#74](https://github.com/BeppeTemp/cartographer/issues/74)) ([466201e](https://github.com/BeppeTemp/cartographer/commit/466201e8a1576435f4ebe2f35357b700f05173bd))

## [0.3.1](https://github.com/BeppeTemp/cartographer/compare/v0.3.0...v0.3.1) (2026-07-27)


### Bug Fixes

* **mcp:** opt-in per-KB tool-name prefix for flat-namespace clients ([#63](https://github.com/BeppeTemp/cartographer/issues/63)) ([ffffb21](https://github.com/BeppeTemp/cartographer/commit/ffffb21c547e927592ecd10fcbaf8d9b6a1951e4))

## [0.3.0](https://github.com/BeppeTemp/cartographer/compare/v0.2.0...v0.3.0) (2026-07-26)


### Features

* **docs:** publish docs/ to GitHub Pages with MkDocs Material ([#58](https://github.com/BeppeTemp/cartographer/issues/58)) ([fa9fc11](https://github.com/BeppeTemp/cartographer/commit/fa9fc1160630ac05d574b1975124bb729514be81))


### Bug Fixes

* **configurator:** adopt orphaned tables in Codex config.toml ([#61](https://github.com/BeppeTemp/cartographer/issues/61)) ([28677c3](https://github.com/BeppeTemp/cartographer/commit/28677c3f7c9e22457c67aa697aeb4266b261ef96)), closes [#50](https://github.com/BeppeTemp/cartographer/issues/50)

## [0.2.0](https://github.com/BeppeTemp/cartographer/compare/v0.1.2...v0.2.0) (2026-07-24)


### Features

* **client:** surface server and client versions with upgrade drift hint ([#49](https://github.com/BeppeTemp/cartographer/issues/49)) ([ba338f3](https://github.com/BeppeTemp/cartographer/commit/ba338f3845984a89fc91d3e6a4fe142ade6b03eb)), closes [#34](https://github.com/BeppeTemp/cartographer/issues/34)
* **cli:** kb create and first-KB guidance ([#39](https://github.com/BeppeTemp/cartographer/issues/39)) ([cdfa2c1](https://github.com/BeppeTemp/cartographer/commit/cdfa2c113a6b31a3e22fc612d38fa7cb2a1b486e))
* **connect:** agent subset selection, 0-KB diagnostics, absolute paths ([#41](https://github.com/BeppeTemp/cartographer/issues/41)) ([89cc4bc](https://github.com/BeppeTemp/cartographer/commit/89cc4bccf904642527474f29a172deb8e4107a32)), closes [#18](https://github.com/BeppeTemp/cartographer/issues/18)
* **connect:** per-KB MCP entries for multi-KB servers ([#44](https://github.com/BeppeTemp/cartographer/issues/44)) ([92d18f5](https://github.com/BeppeTemp/cartographer/commit/92d18f53bb2272d602416bef126fcfdcb336d7ec)), closes [#25](https://github.com/BeppeTemp/cartographer/issues/25)
* **http:** readiness signal and per-KB path routing ([#30](https://github.com/BeppeTemp/cartographer/issues/30)) ([926617c](https://github.com/BeppeTemp/cartographer/commit/926617c055447a1bfc7096106fb1ed75157bcdcf))
* **import:** commit flag, map scaffold, dir-as-concept ([#45](https://github.com/BeppeTemp/cartographer/issues/45)) ([0b05aee](https://github.com/BeppeTemp/cartographer/commit/0b05aeeac513479f2e4136bd62cfc158266a73d6)), closes [#23](https://github.com/BeppeTemp/cartographer/issues/23)
* **index:** content-hash reconciliation and reindex tool ([#43](https://github.com/BeppeTemp/cartographer/issues/43)) ([9163c06](https://github.com/BeppeTemp/cartographer/commit/9163c068f1307d3cfb6c500e2d1b1098bc02a55d)), closes [#22](https://github.com/BeppeTemp/cartographer/issues/22)
* **mcp:** changes_since digest tool ([#48](https://github.com/BeppeTemp/cartographer/issues/48)) ([9736ede](https://github.com/BeppeTemp/cartographer/commit/9736ede3641725fbca71f3a0f6f0f8dc27e23d3f)), closes [#27](https://github.com/BeppeTemp/cartographer/issues/27)
* **mcp:** frontmatter unset in concept_patch, map_delete tool ([#38](https://github.com/BeppeTemp/cartographer/issues/38)) ([bece5c7](https://github.com/BeppeTemp/cartographer/commit/bece5c76a27d99a7e9b745b4f03a00479e6e5624))
* **onboarding:** agent-driven install — kb clone, runbook, prompt template ([#46](https://github.com/BeppeTemp/cartographer/issues/46)) ([7449232](https://github.com/BeppeTemp/cartographer/commit/744923206654a99a788dd29c1b9bfa15c5203c09)), closes [#36](https://github.com/BeppeTemp/cartographer/issues/36)
* **skills:** bundled cartographer-ops skill ([#42](https://github.com/BeppeTemp/cartographer/issues/42)) ([b37604a](https://github.com/BeppeTemp/cartographer/commit/b37604ad5e440d6b7256c8297ac16dbcd847caa1)), closes [#35](https://github.com/BeppeTemp/cartographer/issues/35)


### Bug Fixes

* **okf:** ignore headings inside code fences ([#28](https://github.com/BeppeTemp/cartographer/issues/28)) ([a9a809a](https://github.com/BeppeTemp/cartographer/commit/a9a809a57863146696359822643843fcb316d4d5))
* **search:** multi-term FTS matching and mode schema coherence ([#40](https://github.com/BeppeTemp/cartographer/issues/40)) ([1781656](https://github.com/BeppeTemp/cartographer/commit/178165610d5de9f7af8b0cc2f0dd348bd8fba845))
* **service:** create data dir on install, tolerate missing data dir, stable plist path ([#29](https://github.com/BeppeTemp/cartographer/issues/29)) ([66311f6](https://github.com/BeppeTemp/cartographer/commit/66311f65d7929a03f8cf32923611d15e11906533))
* **sync:** pull remote changes on the read path ([#47](https://github.com/BeppeTemp/cartographer/issues/47)) ([33e67a0](https://github.com/BeppeTemp/cartographer/commit/33e67a03931490cae938fa77d31eaca0cc4df181)), closes [#26](https://github.com/BeppeTemp/cartographer/issues/26)

## [0.1.2](https://github.com/BeppeTemp/cartographer/compare/v0.1.1...v0.1.2) (2026-07-18)


### Bug Fixes

* match MCP registry server name casing to the GitHub account ([81183e4](https://github.com/BeppeTemp/cartographer/commit/81183e454b9dcf6755fc9ae4b22b37cba4efe0a4))

## [0.1.1](https://github.com/BeppeTemp/cartographer/compare/v0.1.0...v0.1.1) (2026-07-18)


### Bug Fixes

* shorten MCP registry description to the 100-char limit ([59dcc5c](https://github.com/BeppeTemp/cartographer/commit/59dcc5c9e7ce1a9db73ddc9f6a3037469757a922))

## 0.1.0 (2026-07-18)


### Features

* initial public release ([9c0fb45](https://github.com/BeppeTemp/cartographer/commit/9c0fb45fa884c2b371308348a05afe533f5fb64a))
* publish to the MCP registry on release ([#5](https://github.com/BeppeTemp/cartographer/issues/5)) ([f4ecb19](https://github.com/BeppeTemp/cartographer/commit/f4ecb199e4c7f9c11354f3224940469476058151))


### Bug Fixes

* pin release-please initial version to 0.1.0 ([491e60a](https://github.com/BeppeTemp/cartographer/commit/491e60ae86c622e9282626de18b3e34e62db64e4))

> Public versioning starts at v0.1.0. Earlier version numbers (the v2.x line)
> belonged to the internal pre-open-source development history and were retired
> when versioning was reset to reflect the project's beta status
> (`docs/decisions/project-governance.md` §D80).
