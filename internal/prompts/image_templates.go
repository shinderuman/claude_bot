package prompts

const promptImageGeneration = `リクエスト: %s

出力形式:
{"svg":"完全なSVGコード"}

SVGは有効な形式とし、コメントを含めないでください。SVGコードを正しくエスケープした1行のJSONを返してください。`

const promptImageGenerationReply = `以下のリクエストに応えて画像を生成しました。画像生成を伝える添え文を40文字以内で書いてください。

リクエスト: %s`
