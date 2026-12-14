/* The three elements the shell owns. Every module reads them from here, so
 * "the app" is one lookup instead of a convention each file repeats. */
export var app = document.getElementById("app");
export var sidebar = document.getElementById("sidebar");
export var shell = document.querySelector(".shell");
