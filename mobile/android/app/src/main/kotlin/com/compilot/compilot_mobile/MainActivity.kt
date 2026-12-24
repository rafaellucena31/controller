package com.compilot.compilot_mobile

import android.Manifest
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.media.RingtoneManager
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
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import androidx.core.content.FileProvider
import io.flutter.embedding.android.FlutterActivity
import io.flutter.embedding.engine.FlutterEngine
import io.flutter.plugin.common.MethodChannel
import java.io.File

// O canal «compilot/device» (lib/core/device.dart): avisa a app quando a rede
// muda, para ela confirmar logo a ligação ao hub, abre noutra app um ficheiro
// que a app descarregou para a sua pasta «abrir», esconde as barras do
// sistema (o ecrã inteiro), abre ecrãs das definições (os da Ajuda) e mostra
// a notificação de um pedido que acabou (tocar nela volta à app, que abre a
// conversa: o método «notice»).
class MainActivity : FlutterActivity() {
    companion object {
        private const val TURNS = "turns" // o canal das notificações
        private const val NOTICE = "compilot_notice" // a conversa, no intent da notificação
        private const val NOTICE_ID = 1 // o id de todas; a conversa vai na etiqueta
    }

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
                "hideInRecents" -> {
                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                        setRecentsScreenshotEnabled(call.argument<Boolean>("on") != true)
                    }
                    result.success(null)
                }
                "settings" -> openScreen(call.argument<String>("screen") ?: "", result)
                "askNotifications" -> {
                    askNotifications()
                    result.success(null)
                }
                "notify" -> {
                    notify(
                        call.argument<String>("key") ?: "",
                        call.argument<String>("title") ?: "",
                        call.argument<String>("text") ?: "",
                        call.argument<String>("detail") ?: "",
                    )
                    result.success(null)
                }
                "cancelNotice" -> {
                    NotificationManagerCompat.from(this).cancel(call.argument<String>("key") ?: "", NOTICE_ID)
                    result.success(null)
                }
                "sound" -> {
                    runCatching {
                        RingtoneManager.getRingtone(
                            applicationContext,
                            RingtoneManager.getDefaultUri(RingtoneManager.TYPE_NOTIFICATION),
                        )?.play()
                    }
                    result.success(null)
                }
                "takeNotice" -> {
                    // A app abriu por uma notificação: diz-se uma vez.
                    val key = intent?.getStringExtra(NOTICE)
                    intent?.removeExtra(NOTICE)
                    result.success(key)
                }
                else -> result.notImplemented()
            }
        }
        makeChannel()
        watchNetwork()
    }

    // Tocou-se numa notificação com a app já aberta.
    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        val key = intent.getStringExtra(NOTICE) ?: return
        intent.removeExtra(NOTICE)
        channel?.invokeMethod("notice", key)
    }

    private fun makeChannel() {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return
        val nm = getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
        val ch = NotificationChannel(TURNS, "Pedidos concluídos", NotificationManager.IMPORTANCE_HIGH)
        ch.description = "Quando um pedido acaba numa conversa que não está à vista."
        nm.createNotificationChannel(ch)
    }

    // A partir do Android 13 as notificações precisam de licença. O sistema
    // só pergunta enquanto o utilizador não responder (ou recusar duas vezes).
    private fun askNotifications() {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU) return
        if (ContextCompat.checkSelfPermission(this, Manifest.permission.POST_NOTIFICATIONS) ==
            PackageManager.PERMISSION_GRANTED
        ) return
        requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), 41)
    }

    // Uma notificação por conversa (a etiqueta é a conversa): um pedido novo
    // na mesma conversa substitui a anterior, e volta a tocar.
    private fun notify(key: String, title: String, text: String, detail: String) {
        if (key.isEmpty()) return
        val nm = NotificationManagerCompat.from(this)
        if (!nm.areNotificationsEnabled()) return
        val open = Intent(this, MainActivity::class.java)
            .addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP)
            .putExtra(NOTICE, key)
        val pi = PendingIntent.getActivity(
            this, key.hashCode(), open,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        val b = NotificationCompat.Builder(this, TURNS)
            .setSmallIcon(R.drawable.ic_stat_done)
            .setContentTitle(title)
            .setContentText(text)
            .setCategory(NotificationCompat.CATEGORY_MESSAGE)
            .setPriority(NotificationCompat.PRIORITY_HIGH)
            .setAutoCancel(true)
            .setContentIntent(pi)
            .setShowWhen(true)
        if (detail.isNotEmpty()) {
            b.setStyle(NotificationCompat.BigTextStyle().bigText("$text\n$detail"))
        }
        try {
            nm.notify(key, NOTICE_ID, b.build())
        } catch (_: SecurityException) {
            // sem licença: não aparece
        }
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
