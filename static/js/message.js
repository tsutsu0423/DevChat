// メッセージの本文を画面に出す形にする（チャット画面で使う）
//
// ・``` で囲んだところは、コードとして枠に入れて表示する（「コピー」ボタン付き）
// ・http:// か https:// で始まる URL は、押すと開けるリンクにする
//
// 【大事】送られてきた文字は、必ず textContent か createTextNode で「ただの文字」として入れる。
// innerHTML で入れると、<script> や <img onerror=...> などを送られたときに、
// 見た人のブラウザでそのまま動いてしまう（XSS）。

// ``` で囲んだところを探す。
//   (?:([\w+#.-]*)[ \t]*\r?\n)?  最初の行に書いた言語の名前（go、js など）。なくてもよい
//   ([\s\S]*?)                   コードの中身。改行も含めて、次の ``` までの一番短いところ
// 閉じる ``` がなければ当てはまらないので、ふつうの文字のまま出る
var CODE_BLOCK = /```(?:([\w+#.-]*)[ \t]*\r?\n)?([\s\S]*?)```/g;

// URL を探す。http:// か https:// で始まるものだけにする
// （javascript: で始まる URL をリンクにすると、押した人のブラウザでスクリプトが動いてしまう）。
// 使える文字を英数字と記号に限るのは、「https://example.comを見て」のように間に空白がなくても、日本語の手前で止めるため
var URL_PATTERN = /https?:\/\/[A-Za-z0-9\-._~:\/?#\[\]@!$&'()*+,;=%]+/g;

// 本文 content を表示する形にして、target（吹き出し）の中に入れる
function renderMessageContent(target, content) {
  var last = 0; // ここまでは入れ終わった、という位置
  for (var match of content.matchAll(CODE_BLOCK)) {
    var code = match[2].replace(/\r?\n$/, ""); // 閉じる ``` の手前の改行は、コードの一部ではないので取る
    if (code.trim() === "") continue; // 中身がなければ、コードとして扱わない

    // コードの前の文。枠の前後はもともと行が分かれるので、くっついている改行を1つ取る（取らないと空の行が見える）
    appendTextWithLinks(target, content.slice(last, match.index).replace(/\r?\n$/, ""));
    target.appendChild(createCodeBlock(match[1], code));
    last = match.index + match[0].length;
    if (content[last] === "\n") last++;
  }
  appendTextWithLinks(target, content.slice(last));
}

// 文字を入れる。中に URL があれば、そこだけリンクにする
function appendTextWithLinks(target, str) {
  var last = 0;
  for (var match of str.matchAll(URL_PATTERN)) {
    var url = trimURL(match[0]);
    if (!URL.canParse(url)) continue; // 「https://」だけなど、URL として正しくないものは文字のまま

    target.appendChild(document.createTextNode(str.slice(last, match.index)));
    var link = document.createElement("a");
    link.className = "message-link";
    link.href = url;
    link.textContent = url;
    link.target = "_blank"; // 別のタブで開く（この画面を離れると、チャットの接続が切れるため）
    link.rel = "noopener noreferrer"; // 開いた先から、この画面を操作させない。どの部屋から来たかも伝えない
    target.appendChild(link);
    last = match.index + url.length;
  }
  if (last < str.length) target.appendChild(document.createTextNode(str.slice(last)));
}

// URL の終わりに付いた、文の一部の記号を外す。
// 例：「(https://example.com)」の「)」や、「https://example.com.」の「.」。
// ただし「https://ja.wikipedia.org/wiki/Go_(x)」のように、開くカッコも URL の中にあれば残す
function trimURL(url) {
  for (;;) {
    var end = url[url.length - 1];
    var unpaired =
      (end === ")" && url.split(")").length > url.split("(").length) ||
      (end === "]" && url.split("]").length > url.split("[").length);
    if (!unpaired && ".,;:!?'*".indexOf(end) === -1) return url;
    url = url.slice(0, -1);
  }
}

// コードの枠を作る（上に言語の名前と「コピー」ボタン、下にコード）
function createCodeBlock(lang, code) {
  var box = document.createElement("div");
  box.className = "code-block";

  var head = document.createElement("div");
  head.className = "code-head";
  var label = document.createElement("span");
  label.textContent = lang || "コード";
  head.appendChild(label);

  var copy = document.createElement("button");
  copy.type = "button";
  copy.className = "code-copy";
  copy.textContent = "コピー";
  copy.addEventListener("click", function () {
    copyCode(code, pre).then(function (message) {
      copy.textContent = message;
      setTimeout(function () {
        copy.textContent = "コピー";
      }, 1500);
    });
  });
  head.appendChild(copy);
  box.appendChild(head);

  // <pre> は空白と改行をそのまま見せる部品、<code> は「これはコード」という印
  var pre = document.createElement("pre");
  pre.tabIndex = 0; // キーボードでも選んで、横にスクロールできるように
  var codeEl = document.createElement("code");
  codeEl.textContent = code;
  pre.appendChild(codeEl);
  box.appendChild(pre);
  return box;
}

// コードをクリップボードに入れ、ボタンに出す言葉を返す
async function copyCode(code, pre) {
  try {
    await navigator.clipboard.writeText(code);
    return "コピーしました";
  } catch (e) {
    // クリップボードが使えないとき（http の画面など）は、コードを選んだ状態にして、手でコピーしてもらう
    window.getSelection().selectAllChildren(pre);
    return "Ctrl+C でコピー";
  }
}
