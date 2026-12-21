package com.compilot.compilot_mobile

import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.net.ConnectivityManager
import android.net.Network
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.provider.Settings
import android.view.View
import android.view.WindowInsets
import android.view.WindowInsetsController
import android.view.inputmethod.InputMethodManager
import android.webkit.MimeTypeMap
import androidx.core.content.FileProvider
import io.flutter.embedding.android.FlutterActivity
import io.flutter.embedding.engine.FlutterEngine
import io.flutter.plugin.common.MethodChannel
import java.io.File

// O canal «compilot/device» (lib/core/device.dart): avisa a app quando a rede
// muda, para ela confirmar logo a ligação ao hub, abre noutra app um ficheiro
// que a app descarregou para a sua pasta «abrir», esconde as barras do
// sistema (o ecrã inteiro) e abre ecrãs das definições (os da Ajuda).
class MainActivity : FlutterActivity() {
    private var channel: MethodChannel? = null
    private var network: ConnectivityManager.NetworkCallback? = null
    private val main = Handler(Looper.getMainLooper())
    private var fullScreen = false

    override fun configureFlutterEngine(flutterEngine: FlutterEngine) {
        super.configureFlutterEngine(flutterEngine)
        val ch = MethodChannel(flutterEngine.dartExecutor.binaryMessenger, "compilot/device")
        channel = ch
        ch.setMethodCallHandler { call, result ->
            when (call.method) {
                "cacheDir" -> result.success(cacheDir.absolutePath)
                "open" -> open(call.argument<String>("path") ?: "", result)
                "fullScreen" -> {
                    fullScreen = call.argument<Boolean>("on") == true
                    applyBars()
                    result.success(null)
                }
                "settings" -> openScreen(call.argument<String>("screen") ?: "", result)
                else -> result.notImplemented()
            }
        }
        watchNetwork()
    }

    override fun onDestroy() {
        val cm = getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
        network?.let { cb -> runCatching { cm?.unregisterNetworkCallback(cb) } }
        network = null
        channel = null
        super.onDestroy()
    }

    // Ao voltar à app (ou a uma janela dela) as barras podem ter voltado.
    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (hasFocus && fullScreen) applyBars()
    }

    // As barras do sistema escondidas aparecem por instantes ao deslizar do
    // topo. No Samsung DeX a barra de título da janela é a captionBar, que
    // entra em systemBars().
    private fun applyBars() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            val c = window.insetsController ?: return
            val bars = WindowInsets.Type.systemBars() or WindowInsets.Type.captionBar()
            if (fullScreen) {
                c.systemBarsBehavior = WindowInsetsController.BEHAVIOR_SHOW_TRANSIENT_BARS_BY_SWIPE
                c.hide(bars)
            } else {
                c.show(bars)
            }
            return
        }
        @Suppress("DEPRECATION")
        val hide = View.SYSTEM_UI_FLAG_IMMERSIVE_STICKY or View.SYSTEM_UI_FLAG_FULLSCREEN or
            View.SYSTEM_UI_FLAG_HIDE_NAVIGATION
        @Suppress("DEPRECATION")
        val keep = window.decorView.systemUiVisibility and hide.inv()
        @Suppress("DEPRECATION")
        window.decorView.systemUiVisibility = if (fullScreen) keep or hide else keep
    }

    // Um ecrã das definições do Android: o do teclado físico (o esquema das
    // teclas) ou as definições do teclado do ecrã em uso. Se o aparelho não o
    // tiver, tenta-se o seguinte da lista.
    private fun openScreen(which: String, result: MethodChannel.Result) {
        val list = Intent(Settings.ACTION_INPUT_METHOD_SETTINGS)
        val intents = when (which) {
            "physicalKeyboard" -> listOf(Intent(Settings.ACTION_HARD_KEYBOARD_SETTINGS), list)
            "keyboard" -> listOfNotNull(keyboardSettings(), list)
            else -> emptyList()
        }
        for (i in intents) {
            try {
                startActivity(i)
                result.success(null)
                return
            } catch (_: ActivityNotFoundException) {
            } catch (_: SecurityException) {
            }
        }
        result.error("no-screen", "o aparelho não tem este ecrã", null)
    }

    // As definições do próprio teclado do ecrã em uso (as do Teclado Samsung).
    private fun keyboardSettings(): Intent? {
        val id = Settings.Secure.getString(contentResolver, Settings.Secure.DEFAULT_INPUT_METHOD) ?: return null
        val imm = getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager ?: return null
        val info = imm.inputMethodList.firstOrNull { it.id == id } ?: return null
        val activity = info.settingsActivity ?: return null
        return Intent(Intent.ACTION_MAIN).setClassName(info.packageName, activity)
    }

    // A rede por omissão mudou (outro Wi-Fi, dados móveis) ou voltou.
    private fun watchNetwork() {
        val cm = getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager ?: return
        val cb = object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(n: Network) = tell()
            override fun onLost(n: Network) = tell()
        }
        runCatching { cm.registerDefaultNetworkCallback(cb) }.onSuccess { network = cb }
    }

    private fun tell() {
        main.post { channel?.invokeMethod("network", null) }
    }

    private fun open(path: String, result: MethodChannel.Result) {
        val root = File(cacheDir, "abrir").canonicalFile
        val file = File(path).canonicalFile
        if (file.parentFile != root || !file.isFile) {
            result.error("path", "o ficheiro não está na pasta da app", null)
            return
        }
        val uri = FileProvider.getUriForFile(this, "$packageName.files", file)
        val mime = MimeTypeMap.getSingleton().getMimeTypeFromExtension(file.extension.lowercase())
            ?: "application/octet-stream"
        val view = Intent(Intent.ACTION_VIEW).setDataAndType(uri, mime)
            .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        try {
            startActivity(view)
            result.success(null)
            return
        } catch (_: ActivityNotFoundException) {
            // Nenhuma app diz abrir este tipo: fica a partilha, que deixa
            // escolher para onde o mandar (Ficheiros, e-mail, Drive...).
        }
        val send = Intent(Intent.ACTION_SEND).setType(mime).putExtra(Intent.EXTRA_STREAM, uri)
            .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        try {
            startActivity(Intent.createChooser(send, file.name).addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION))
            result.success(null)
        } catch (_: ActivityNotFoundException) {
            result.error("no-app", "nenhuma app abre este tipo de ficheiro", null)
        }
    }
}
