// ライトとダークの切り替え（全画面で共通）
//
// 色そのものは base.css にあり、<html data-theme="dark"> のときにダークの色に変わる。
// このファイルの仕事は、data-theme を "light" か "dark" に決めて付けることと、切り替えボタンを動かすこと。
//
// 各画面の <head> の中で、CSS の後に <script src="/static/js/theme.js"></script> と読み込む。
// <head> で読むのは、画面が描かれる前に色を決めるため（body の後で読むと、一瞬ライトで出てから
// ダークに変わり、ちらついて見える）。そのため、ボタンの準備はページを読み終えてから行う。
(function () {
  var STORAGE_KEY = "devchat-theme"; // 本人が選んだテーマ（"light" か "dark"）。選んでいなければ空
  var root = document.documentElement; // <html> 要素
  var darkQuery = window.matchMedia("(prefers-color-scheme: dark)"); // OS がダークモードか

  // localStorage は、プライベートブラウズなどで使えないと例外を出すことがある。
  // 使えなくても画面は動くように、失敗したら「選んでいない」として扱う
  function savedTheme() {
    try {
      return localStorage.getItem(STORAGE_KEY);
    } catch (e) {
      return null;
    }
  }

  // 今の画面のテーマ。本人が選んだものを優先し、選んでいなければ OS の設定に合わせる
  function currentTheme() {
    var saved = savedTheme();
    if (saved === "light" || saved === "dark") return saved;
    return darkQuery.matches ? "dark" : "light";
  }

  // ボタンの表示を今のテーマに合わせる。
  // ボタンには「押すとどうなるか」を出す（ライトのときは月 ☾ で「ダークにする」）
  function updateButtons(theme) {
    var buttons = document.querySelectorAll(".theme-toggle");
    for (var i = 0; i < buttons.length; i++) {
      var label = theme === "dark" ? "ライトモードにする" : "ダークモードにする";
      buttons[i].textContent = theme === "dark" ? "☀" : "☾";
      buttons[i].title = label;                   // マウスを乗せたときに出る説明
      buttons[i].setAttribute("aria-label", label); // 読み上げソフト向けの説明（記号だけでは伝わらないため）
    }
  }

  function apply(theme) {
    root.setAttribute("data-theme", theme);
    updateButtons(theme);
  }

  // ① 画面が描かれる前に、すぐテーマを付ける
  apply(currentTheme());

  // ② 本人がまだ選んでいない間は、OS の設定を途中で変えたときにも合わせる
  darkQuery.addEventListener("change", function () {
    if (!savedTheme()) apply(currentTheme());
  });

  // ③ 別のタブで切り替えたら、このタブも合わせる（storage は、ほかのタブが localStorage を変えたときに届く）
  window.addEventListener("storage", function (e) {
    if (e.key === STORAGE_KEY) apply(currentTheme());
  });

  // ④ ページを読み終えたら、切り替えボタンを動くようにする
  document.addEventListener("DOMContentLoaded", function () {
    updateButtons(currentTheme());

    var buttons = document.querySelectorAll(".theme-toggle");
    for (var i = 0; i < buttons.length; i++) {
      buttons[i].addEventListener("click", function () {
        var next = currentTheme() === "dark" ? "light" : "dark";
        try {
          localStorage.setItem(STORAGE_KEY, next); // 次に開いたときも同じテーマにする
        } catch (e) {
          // 保存できなくても、今の画面は切り替える
        }
        apply(next);
      });
    }
  });
})();
