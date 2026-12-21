package prompts

import "claude_bot/internal/model"

const personalFactCategories = `【抽出対象】
- 永続的な属性（職業、居住地、出身地、年齢層、家族構成）
- 明確な嗜好（好きなもの、趣味、推し）
- 重要な経験、経歴、達成したこと、資格
- 所有物（ペット、車、機材）`

const personalFactKeys = `【標準キー】
- preference: 好きなもの、趣味、推し
- attribute: 性格、特徴、属性
- occupation: 職業、仕事、役割
- location: 居住地、出身地、活動場所
- possession: 所有物、ペット
- experience: 経験、経歴、資格
当てはまらない場合は内容に合った日本語キーを使ってください。`

var promptFactExtraction = `ユーザーの発言から長期保存すべき事実を抽出してください。

` + personalFactCategories + `

【除外対象】
- 一時的な状態や行動、質問・依頼、その場の感想や意見
- アカウントのメタ情報（ユーザー名、表示名、フォロワー数）
- 自動投稿を識別するためのタグからのBot判定

` + personalFactKeys + `

発言者の表示名: %s
発言者のAcct: %s
発言: %s

- 発言者自身の事実はtargetに発言者のAcctを入れてください。
- 他のユーザーの事実は、そのユーザーのAcctを指定してください。
- 誰の事実か特定できない場合は抽出しないでください。%s

` + Messages.Instruction.CompactJSON + `
` + Messages.Instruction.EmptyArray

var promptURLContentFactExtraction = `WebページからSNSで共有する価値のある一般知識を抽出してください。各項目はそれだけで意味が通じる簡潔な要約にしてください。

【抽出対象とキー】
- news: ニュース、出来事
- release: リリース、アップデート
- knowledge: 知識、技術情報、雑学
- event: イベント、開催情報
- product: 製品、サービス

ナビゲーション、広告、著作権表示、文脈のない些末な数値、投稿者個人の感想や挨拶は除外してください。

【Webページの内容】
%s

- targetは"__general__"としてください。
- target_usernameはWebサイトのドメイン名やサイト名を入力してください。

` + Messages.Instruction.CompactJSON + `
` + Messages.Instruction.EmptyArray

var promptSummaryFactExtraction = `会話要約から長期保存すべき事実を抽出してください。対象ユーザー本人の明示的な申告だけを対象とし、アシスタントの提案、第三者の発言、引用、発言者が不明な情報は除外してください。

` + personalFactCategories + `

一時的な状態や単発の行動は除外してください。

` + personalFactKeys + `

対象ユーザーのAcct: %s
【会話要約】
%s

- targetは対象ユーザーのAcctとしてください。
- target_usernameは要約に明記された名前を使用し、不明なら空文字としてください。

` + Messages.Instruction.CompactJSON + `
` + Messages.Instruction.EmptyArray

var promptFactQuery = `ユーザーの発言に関連する記憶を検索するため、対象者と事実のキーを推測してください。

発言者: %s (Acct: %s)
発言: %s

【対象者】
- 発言者自身が対象なら発言者のAcct、他のユーザーが対象ならそのAcctを指定してください。
- 特定の対象がなければ発言者本人を対象としてください。

【キー】
- 標準キーと、必要に応じて具体的な既存キーの候補を挙げてください。
- 好きなもの・趣味: preference
- 職業: occupation、居住地: location、所有物: possession
- 同僚について: colleague_profile、` + model.SystemColleagueProfileKeyPrefix + `、その人の名前
- 最近覚えたこと: knowledge、news
- 挨拶やその場の入力だけで答えられる計算など、記憶が不要なら両方の配列を空にしてください。

keysには検索するキーを、target_candidatesには対象のAcctを入れてください。keysが空ならtarget_candidatesも空配列にしてください。

` + Messages.Instruction.CompactJSONObject
